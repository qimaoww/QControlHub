#!/usr/bin/env python3
"""Call the configured QControlHub API with bounded waits and safe output."""
import argparse
import base64
import datetime
import email.utils
import hashlib
import ipaddress
import json
import math
import os
from pathlib import Path
import queue
import re
import secrets
import socket
import ssl
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

BODY_LIMIT = 16 * 1024 * 1024
RESPONSE_LIMIT = 32 * 1024 * 1024
METHODS = ("GET", "POST", "PUT", "PATCH", "DELETE")
ID = re.compile(r"(?:agt|cfg|tsk|shr|usr|crt|key|req|tpl|ndg|trf|sst|ssi|cor|cac|log|dpb|drs)_[0-9a-f]{16}")
PROBE_PATH = re.compile(r"/dashboard/probes/dpb_[0-9a-f]{16}(?:/(history|run|stop|routes(?:/(?:trace|stop))?))?")
RFC3339 = re.compile(
    r"[0-9]{4}-[0-9]{2}-[0-9]{2}T(?:[01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]"
    r"(?:\.[0-9]{1,9})?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])"
)
DIAGNOSTIC_STATES = {"preparing", "running", "stopping", "cleanup_pending", "failed", "canceled", "succeeded"}
PROBE_OUTCOMES = {"reachable", "unreachable", "inconclusive"}
# Only these audited pattern shapes are safe to echo. A schema pattern alone
# does not make a string safe (it could still permit arbitrary prose).
SAFE_PREFERENCE_PATTERNS = {
    r"^\d{4}-\d{2}$", r"^\d{4}-\d{2}-\d{2}$", r"^(?:\d{4}-\d{2}-\d{2}|)$",
    r"^(?:agt_[0-9a-f]{16}|)$", r"^(?:ndg_[0-9a-f]{16}|)$",
    r"^(?:agt_[a-z0-9]+(?:_[a-z0-9]+)*|)$", r"^(?:agt_[a-z0-9]+(?:_[a-z0-9]+)*/(?:shr_[0-9a-f]{16})?|)$",
    r"^(?:agt_[0-9a-f]{16}/(?:shr_[0-9a-f]{16})?|)$", r"^(?:main|shr_[0-9a-f]{16}|)$",
}
TASK_PATH = re.compile(r"(?:/tasks|/agents/agt_[0-9a-f]{16}/tls-migrations)/(tsk_[a-f0-9]{16})")
MIGRATE_PATH = re.compile(r"(/agents/agt_[0-9a-f]{16})/configs/(?:xray|mihomo|sing-box)/server-inbounds/[^/]+/tls-frontend/migrate")
SUBMISSION_PATH = re.compile(r"/agents/agt_[0-9a-f]{16}/configs/(?:mihomo|xray|sing-box|ss-rust)/(?:server-inbounds|source|outbounds)")
STATES = {"pending", "running", "succeeded", "failed", "canceled", "online", "offline", "unknown",
          "verifying", "rolling_back", "rolled_back", "recovery_incomplete", "blocked", "runtime_evidence_required"}
CODES = {"invalid_input", "authentication_failed", "permission_denied", "not_found", "conflict", "rate_limited", "internal_error", "service_unavailable",
         "stale_version", "instance_changed", "unsupported_mode", "port_group_incomplete", "port_group_unauthorized",
         "dependency_missing", "port_conflict", "route_conflict", "proxy_type_conflict", "business_validation_failed",
         "rollback_failed", "deployment_drift", "certificate_unauthorized", "certificate_binding_changed",
         "certificate_change_required", "ingress_unauthorized", "pending_tasks", "agent_offline",
         "unsupported_target_configuration", "state_unverified", "tls_certificate_conflict", "backend_port_conflict",
         "task_schema_incompatible", "stale_plan", "agent_upgrade_required", "read_timeout"}
ENGINES = {"sing-box", "xray", "mihomo", "ss-rust"}


class Failure(Exception):
    def __init__(self, classification, **fields):
        self.result = {"classification": classification, **fields}


class SafeParser(argparse.ArgumentParser):
    def error(self, message):
        raise Failure("invalid_arguments")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, file, code, message, headers, target):
        return None


def target_url(base, path):
    panel = urllib.parse.urlsplit(base)
    try:
        loopback = ipaddress.ip_address(panel.hostname or "").is_loopback
    except ValueError:
        loopback = panel.hostname == "localhost"
    if not panel.hostname or (panel.scheme != "https" and not (panel.scheme == "http" and loopback)):
        raise Failure("invalid_base")
    if panel.username is not None or panel.password is not None or panel.query or panel.fragment or not panel.path.rstrip("/").endswith("/api/v1"):
        raise Failure("invalid_base")
    request = urllib.parse.urlsplit(path)
    decoded = urllib.parse.unquote(request.path)
    if (not path.startswith("/") or request.scheme or request.netloc or decoded.startswith("//")
            or request.fragment or "\\" in decoded or "%" in decoded or any(ord(c) < 32 for c in path + decoded)
            or any(part in (".", "..") for part in decoded.split("/"))):
        raise Failure("invalid_path")
    return base.rstrip("/") + path


def read_body(args):
    if not args.stdin and args.body_file is None:
        return None
    if args.method == "GET":
        raise Failure("invalid_body")
    if args.stdin:
        data = sys.stdin.buffer.read(BODY_LIMIT + 1)
    else:
        with open(args.body_file, "rb") as source:
            data = source.read(BODY_LIMIT + 1)
    if len(data) > BODY_LIMIT:
        raise Failure("body_too_large")
    try:
        json.loads(data, parse_constant=lambda _: invalid_json())
    except (UnicodeError, ValueError, RecursionError):
        raise Failure("invalid_json")
    return data


def invalid_json():
    raise ValueError()


def catalog():
    path = Path(__file__).resolve().parents[1] / "references/openapi.json"
    if not path.is_file():
        # Repository source tree. The distributed ZIP includes references/.
        path = Path(__file__).resolve().parents[3] / "contract/openapi.json"
    return json.loads(path.read_bytes())


def read_media(path, contract, field):
    parts = urllib.parse.urlsplit(path).path.split("/")
    for route, methods in contract["paths"].items():
        op = methods.get("get", {})
        if not op.get("x-api-key"):
            continue
        template = route.removeprefix("/api/v1").split("/")
        if len(template) != len(parts) or not all(
            actual == pattern or (actual and pattern.startswith("{") and pattern.endswith("}"))
            for actual, pattern in zip(parts, template)
        ):
            continue
        content = op["responses"].get("200", {}).get("content", {})
        if field is not None:
            if "application/json" in content:
                return "application/json"
            break
        if route == "/api/v1/agents/{id}/configs/{engine}/client-access":
            return "application/json"
        for media, spec in content.items():
            if spec.get("schema", {}).get("format") == "binary":
                return media
    raise Failure("invalid_download_target")


def selected_scalar(value, pointer):
    for token in pointer[1:].split("/"):
        token = token.replace("~1", "/").replace("~0", "~")
        if isinstance(value, dict) and token in value:
            value = value[token]
        elif isinstance(value, list) and re.fullmatch(r"0|[1-9][0-9]{0,9}", token):
            index = int(token)
            if index >= len(value):
                raise Failure("field_missing")
            value = value[index]
        else:
            raise Failure("field_missing")
    if isinstance(value, (dict, list)):
        raise Failure("scalar_field_required")
    return value


def save_download(destination, value):
    if isinstance(value, dict) and isinstance(value.get("content"), str):
        value = value["content"].encode("utf-8")
    if not isinstance(value, bytes):
        raise Failure("invalid_download_response")
    try:
        fd = os.open(destination, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0), 0o600)
    except OSError:
        raise Failure("download_destination_unavailable")
    try:
        with os.fdopen(fd, "wb") as output:
            output.write(value)
    except BaseException:
        os.unlink(destination)
        raise
    return {"bytes_saved": len(value)}


def allowed(value, options):
    return isinstance(value, str) and value in options


def resource(item):
    if not isinstance(item, dict):
        return {}
    result = {}
    for field in ("id", "owner_id", "share_id", "certificate_id", "agent_id", "task_id", "submission_id", "config_id", "user_id", "workspace_id", "instance_id", "request_id", "pair_id", "last_session_id"):
        value = item.get(field)
        if isinstance(value, str) and ID.fullmatch(value):
            result[field] = value
    for field in ("version", "revision", "config_version", "deployed_version", "certificate_version", "attempt", "public_port", "backend_port"):
        if type(item.get(field)) is int:
            result[field] = item[field]
    for field, options in (("status", STATES | {"not_executed", "queued"}), ("engine", ENGINES), ("target_mode", {"caddy", "nginx"}),
                           ("from", {"caddy", "nginx"}), ("to", {"caddy", "nginx"}),
                           ("transport", {"websocket", "httpupgrade", "http", "xhttp"})):
        if allowed(item.get(field), options):
            result[field] = item[field]
    if result.get("id", "").startswith("tsk_") and item.get("forward_chain") is True:
        result["forward_chain"] = True
        if matches(item.get("forward_operation_id"), r"fwd_[0-9a-f]{16}"):
            result["forward_operation_id"] = item["forward_operation_id"]
    if result.get("id", "").startswith("ndg_") and allowed(
        item.get("state"), DIAGNOSTIC_STATES
    ):
        result["state"] = item["state"]
        if item.get("summary_only") is True:
            result["summary_only"] = True
    return result


def batch_item(row):
    result = resource(row)
    if not isinstance(row, dict):
        return result
    if matches(row.get("batch_id"), r"[0-9a-f]{32}"):
        result["batch_id"] = row["batch_id"]
    if row.get("instance_id") == "":
        result["instance_id"] = ""
    if row.get("status") == "skipped":
        result["status"] = "skipped"
    if allowed(row.get("action"), {"validate", "deploy", "start", "stop", "restart", "upgrade-agent", "install", "configure-tcp"}):
        result["action"] = row["action"]
    if type(row.get("current_version")) is int:
        result["current_version"] = row["current_version"]
    if type(row.get("applied")) is bool:
        result["applied"] = row["applied"]
    return result


def certificate_receipt(value):
    result = resource(value)
    if matches(value.get("operation_id"), r"[0-9a-f]{32}"):
        result["operation_id"] = value["operation_id"]
    if matches(value.get("order_id"), r"cor_[0-9a-f]{16}"):
        result["order_id"] = value["order_id"]
    if allowed(value.get("status"), {"issued", "retrying", "waiting_dns", "validating", "canceling"}):
        result["status"] = value["status"]
    if type(value.get("reused")) is bool:
        result["reused"] = value["reused"]
    return result


def route_identity(row):
    result = resource(row)
    if not isinstance(row, dict):
        return result
    if row.get("instance_id") == "":
        result["instance_id"] = ""
    # Both names can be user supplied. Retain correlation without printing them.
    for field in ("path", "tag"):
        if isinstance(row.get(field), str):
            result[field + "_sha256"] = hashlib.sha256(row[field].encode()).hexdigest()
    return result


def preview(value):
    result = resource(value)
    plan = value.get("plan_id")
    if isinstance(plan, str) and re.fullmatch("[0-9a-f]{64}", plan):
        result["plan_id"] = plan
    result["members"] = []
    for member in value.get("members", []):
        safe = route_identity(member)
        result["members"].append(safe)
    result["blockers"] = [v if allowed(v, CODES) else "unknown_blocker" for v in value["blockers"]]
    checks = {"agent_listener_ownership_ipv4_ipv6", "proxy_config_and_service", "original_client_round_trip", "restore_original_paths"}
    result["runtime_checks"] = [v for v in value.get("runtime_checks", []) if allowed(v, checks)]
    if type(value.get("connection_interruption_possible")) is bool:
        result["connection_interruption_possible"] = value["connection_interruption_possible"]
    return result


def migration(value):
    result = resource(value)
    if allowed(value.get("state"), STATES | {"unchanged"}):
        result["state"] = value["state"]
    if isinstance(value.get("plan"), dict):
        result["plan"] = preview(value["plan"])
    receipt = value.get("result")
    if isinstance(receipt, dict):
        safe = {}
        if allowed(receipt.get("step"), {"preflight", "handoff", "verify", "restore", "complete"}):
            safe["step"] = receipt["step"]
        if allowed(receipt.get("code"), CODES):
            safe["code"] = receipt["code"]
        safe["paths"] = []
        for row in receipt.get("paths", []):
            if isinstance(row, dict):
                path = route_identity(row)
                for phase in ("candidate", "recovery"):
                    if allowed(row.get(phase), {"succeeded", "failed", "unknown"}):
                        path[phase] = row[phase]
                safe["paths"].append(path)
        result["result"] = safe
    return result


def matches(value, pattern):
    return isinstance(value, str) and re.fullmatch(pattern, value, re.ASCII) is not None


def timestamp(value):
    if not isinstance(value, str) or not RFC3339.fullmatch(value):
        return False
    try:
        datetime.date.fromisoformat(value[:10])
    except ValueError:
        return False
    return True


def telemetry(item, *, booleans=(), integers=(), numbers=(), times=()):
    result = {field: item[field] for field in booleans if type(item.get(field)) is bool}
    result.update({field: item[field] for field in integers if type(item.get(field)) is int})
    for field in numbers:
        value = item.get(field)
        if type(value) is int or (type(value) is float and math.isfinite(value)):
            result[field] = value
    result.update({field: item[field] for field in times if timestamp(item.get(field))})
    return result


def project_rows(rows, projection):
    return [projection(row) for row in rows if isinstance(row, dict)] if isinstance(rows, list) else []


def quality_options(options):
    if not isinstance(options, dict):
        return {}
    result = telemetry(options, booleans=("all_ips",), integers=("family", "timeout_seconds"))
    if allowed(options.get("language"), {"cn", "en"}):
        result["language"] = options["language"]
    return result


def quality_record(row):
    # Never pass through detector JSON, addresses, diagnostics or printed text.
    result = resource(row)
    result.update(telemetry(row, booleans=("enabled", "reused"), times=("next_run_at", "created_at", "finished_at")))
    report = row.get("result") if isinstance(row.get("result"), dict) else {}
    options = row.get("options", row.get("ip_quality_options", report.get("options")))
    if options is not None:
        result["options"] = quality_options(options)
    if report:
        result["failures"] = [{"reason": item["reason"]} for item in report.get("failures", [])
                              if isinstance(item, dict) and allowed(item.get("reason"), {"failed", "timeout", "mismatch", "size"})]
        result["archives"] = project_rows(row.get("archives"), lambda item: telemetry(item, integers=("family", "index", "size")))
    return result


def measurement_record(row):
    result = resource(row)
    result.update(telemetry(row, booleans=("bidirectional", "reverse"), numbers=("value",), times=("created_at",)))
    for field, choices in (("status", {"succeeded", "canceled", "failed", "unreached"}),
                           ("tool", {"ping", "traceroute", "mtr", "iperf3"}),
                           ("protocol", {"icmp", "tcp", "udp"}), ("family", {"IPv4", "IPv6"}),
                           ("unit", {"ms", "Mbit/s", "跳"})):
        if allowed(row.get(field), choices):
            result[field] = row[field]
    if matches(row.get("date"), r"[0-9]{4}-[0-9]{2}-[0-9]{2}"):
        result["date"] = row["date"]
    return result


def forward_option(row):
    target = row.get("target")
    if not isinstance(target, dict):
        return {}
    result = {"target": route_identity(target), "relay": target.get("protocol") == "port-forward"}
    for source, output in ((target, result["target"]), (row, result)):
        if type(source.get("port")) is int and 1 <= source["port"] <= 65535:
            output["port"] = source["port"]
    if allowed(row.get("network"), {"tcp", "udp", "tcp,udp"}):
        result["network"] = row["network"]
    return result


def forward_step(row):
    result = route_identity(row)
    if type(row.get("blocked")) is bool:
        result["blocked"] = row["blocked"]
    if type(row.get("port")) is int and 1 <= row["port"] <= 65535:
        result["port"] = row["port"]
    if allowed(row.get("agent_status"), {"online", "offline"}):
        result["agent_status"] = row["agent_status"]
    return result


def probe_endpoint(item):
    result = {}
    if matches(item.get("agent_id"), r"agt_[0-9a-f]{16}"):
        result["agent_id"] = item["agent_id"]
    if matches(item.get("instance_id"), r"(?:shr_[0-9a-f]{16})?"):
        result["instance_id"] = item["instance_id"]
    if type(item.get("port")) is int and 1 <= item["port"] <= 65535:
        result["port"] = item["port"]
    return result


def probe_directions(item, result, *, history=False):
    for field in ("forward", "reverse"):
        direction = item.get(field)
        if not isinstance(direction, dict):
            continue
        latency = ("avg_ms", "min_ms", "max_ms", "loss_percent")
        if history:
            result[field] = telemetry(direction, integers=("sample_count", "reached_count"), numbers=latency)
        else:
            outcome = direction.get("outcome")
            metrics = () if outcome == "inconclusive" else latency + ("p95_ms", "stdev_ms")
            projected = telemetry(direction, booleans=("reached",), integers=("sent", "received", "refused"), numbers=metrics)
            if type(direction.get("port")) is int and 1 <= direction["port"] <= 65535:
                projected["port"] = direction["port"]
            if allowed(direction.get("protocol"), {"icmp", "tcp"}):
                projected["protocol"] = direction["protocol"]
            if allowed(direction.get("tcp_status"), {"connected", "refused", "timeout", "error"}):
                projected["tcp_status"] = direction["tcp_status"]
            if allowed(outcome, PROBE_OUTCOMES):
                projected["outcome"] = outcome
            result[field] = projected
    return result


def probe_hop(item):
    return probe_directions(item, telemetry(item, integers=("hop_index",)))


def dashboard_probe_pair(item):
    result = telemetry(item, booleans=("bidirectional", "auto_enabled", "capture_route_on_anomaly", "group_name_auto"),
                       integers=("revision", "auto_interval_seconds"),
                       times=("created_at", "updated_at", "last_run_at", "next_run_at"))
    for field, pattern in (("id", r"dpb_[0-9a-f]{16}"), ("last_session_id", r"ndg_[0-9a-f]{16}")):
        if matches(item.get(field), pattern):
            result[field] = item[field]
    if allowed(item.get("target_mode"), {"", "ip"}):
        result["target_mode"] = item["target_mode"]
    if allowed(item.get("active_state"), DIAGNOSTIC_STATES):
        result["active_state"] = item["active_state"]
    if isinstance(item.get("group_name"), str):
        result["group_name_sha256"] = hashlib.sha256(item["group_name"].encode()).hexdigest()
    for field in ("node1", "node2"):
        if isinstance(item.get(field), dict):
            result[field] = probe_endpoint(item[field])
    if isinstance(item.get("nodes"), list):
        result["nodes"] = project_rows(item["nodes"], probe_endpoint)
    if isinstance(item.get("availability"), dict):
        result["availability"] = telemetry(item["availability"], booleans=(
            "ready", "node1_online", "node1_granted", "node1_ping", "node1_tcp_probe",
            "node2_online", "node2_granted", "node2_ping", "node2_tcp_probe",
        ))
    latest = item.get("latest")
    if isinstance(latest, dict):
        sample = probe_directions(latest, telemetry(latest, times=("sampled_at",)))
        if isinstance(latest.get("hops"), list):
            sample["hops"] = project_rows(latest["hops"], probe_hop)
        result["latest"] = sample
    return result


def probe_route_session(item):
    result = telemetry(item, times=("created_at", "updated_at"))
    if matches(item.get("id"), r"ndg_[0-9a-f]{16}"):
        result["id"] = item["id"]
    if allowed(item.get("state"), DIAGNOSTIC_STATES | {"ready"}):
        result["state"] = item["state"]
    return result


def probe_route_hop(item):
    return telemetry(
        item,
        booleans=("reached",),
        integers=("ttl", "sent", "received", "multi_path_count"),
        numbers=("avg_ms", "min_ms", "max_ms", "loss_percent"),
    )


def probe_route_snapshot(item):
    result = telemetry(
        item,
        booleans=("reached", "changed_from_previous"),
        integers=("hop_index", "hop_count", "previous_hop_count"),
        numbers=("target_avg_ms", "target_loss_percent", "previous_avg_ms"),
        times=("captured_at",),
    )
    for field, pattern in (
        ("id", r"drs_[0-9a-f]{16}"),
        ("pair_id", r"dpb_[0-9a-f]{16}"),
        ("session_id", r"ndg_[0-9a-f]{16}"),
        ("source_agent_id", r"agt_[0-9a-f]{16}"),
        ("target_agent_id", r"agt_[0-9a-f]{16}"),
    ):
        if matches(item.get(field), pattern):
            result[field] = item[field]
    if type(item.get("port")) is int and 1 <= item["port"] <= 65535:
        result["port"] = item["port"]
    for field, choices in (
        ("direction", {"forward", "reverse"}),
        ("mode", {"mtr", "traceroute"}),
        ("protocol", {"icmp", "tcp"}),
        ("trigger", {"manual", "anomaly"}),
        ("stop_reason", {"destination_reached", "max_hops", "unreachable", "canceled"}),
    ):
        if allowed(item.get(field), choices):
            result[field] = item[field]
    result["hops"] = project_rows(item.get("hops"), probe_route_hop)
    return result


def dashboard_probe_routes(item):
    result = telemetry(item, integers=("hop_index",))
    if matches(item.get("pair_id"), r"dpb_[0-9a-f]{16}"):
        result["pair_id"] = item["pair_id"]
    if allowed(item.get("direction"), {"forward", "reverse"}):
        result["direction"] = item["direction"]
    result["snapshots"] = project_rows(item.get("snapshots"), probe_route_snapshot)
    if isinstance(item.get("active_session"), dict):
        result["active_session"] = probe_route_session(item["active_session"])
    return result


def probe_history_point(item):
    result = telemetry(item, integers=("sample_count",), times=("bucket_start", "bucket_end"))
    return probe_directions(item, result, history=True)


def dashboard_probe_history(item):
    result = telemetry(item, booleans=("bidirectional",), integers=("bucket_seconds", "hop_index"), times=("from", "to"))
    if matches(item.get("pair_id"), r"dpb_[0-9a-f]{16}"):
        result["pair_id"] = item["pair_id"]
    if allowed(item.get("range"), {"1h", "6h", "24h", "7d"}):
        result["range"] = item["range"]
    if isinstance(item.get("summary"), dict):
        summary = item["summary"]
        result["summary"] = probe_directions(summary, telemetry(summary, integers=("sample_count",)), history=True)
    result["points"] = project_rows(item.get("points"), probe_history_point)
    return result


def node_metric_sample(item):
    return telemetry(item, booleans=("cpu_available", "memory_available", "network_rate_available"),
                     integers=("cpu_cores", "memory_used_bytes", "memory_total_bytes", "disk_used_bytes", "disk_total_bytes",
                               "network_rx_bytes", "network_tx_bytes", "rx_rate_bps", "tx_rate_bps"),
                     numbers=("cpu_percent", "memory_percent"), times=("sampled_at",))


def panel_metric_sample(item):
    return telemetry(item, booleans=("cpu_available", "memory_available", "disk_available",
                                     "network_available", "network_rate_available"),
                     integers=("memory_used_bytes", "memory_total_bytes", "disk_used_bytes", "disk_total_bytes",
                               "network_rx_bps", "network_tx_bps"),
                     numbers=("cpu_percent",), times=("collected_at",))


def panel_metrics(item):
    result = panel_metric_sample(item)
    result.update(telemetry(item, integers=("network_rx_bytes", "network_tx_bytes"), times=("network_sampled_at",)))
    runtime = item.get("panel_runtime")
    if isinstance(runtime, dict):
        safe = telemetry(runtime, integers=("sample_interval_seconds", "sample_window_count", "sample_window_capacity",
                                            "goroutines", "process_uptime_seconds"))
        if matches(runtime.get("go_version"), r"go[0-9]+\.[0-9]+(?:\.[0-9]+)?"):
            safe["go_version"] = runtime["go_version"]
        result["panel_runtime"] = safe
    if isinstance(item.get("history"), list):
        result["history"] = project_rows(item["history"], panel_metric_sample)
    return result


def fleet_reading(row):
    result = resource(row)
    if allowed(row.get("status"), {"online", "offline"}):
        result["status"] = row["status"]
    result.update(telemetry(row, booleans=("can_manage",), times=("last_seen",)))
    if isinstance(row.get("metrics"), dict):
        metrics = row["metrics"]
        result["metrics"] = panel_metric_sample(metrics)
        result["metrics"].update(telemetry(metrics, integers=("cpu_cores", "network_rx_bytes", "network_tx_bytes")))
    if isinstance(row.get("runtime"), dict):
        result["runtime"] = {}
        for engine, runtime in row["runtime"].items():
            if engine not in ENGINES or not isinstance(runtime, dict):
                continue
            state = telemetry(runtime, booleans=("installed",))
            if allowed(runtime.get("service_status"), {"active", "inactive", "failed", "unknown", "running"}):
                state["service_status"] = runtime["service_status"]
            result["runtime"][engine] = state
    return result


def traffic_bucket(row):
    result = telemetry(row, booleans=("peak_sampled",), integers=(
        "received_bytes", "sent_bytes", "used_bytes", "policy_count", "sample_count",
        "undated_received_bytes", "undated_sent_bytes", "month_undated_received_bytes", "month_undated_sent_bytes",
        "peak_receive_bps", "peak_send_bps", "current_policy_count", "current_received_bytes", "current_sent_bytes"))
    for field, pattern in (("agent_id", r"agt_[0-9a-f]{16}"), ("day", r"[0-9]{4}-[0-9]{2}-[0-9]{2}"),
                           ("undated_since", r"[0-9]{4}-[0-9]{2}-[0-9]{2}")):
        if matches(row.get(field), pattern):
            result[field] = row[field]
    return result


def project(path, value, contract):
    url = urllib.parse.urlsplit(path)
    if url.path == "/agents" and urllib.parse.parse_qs(url.query).get("view") in (["monitor"], ["dashboard"], ["detail"]):
        return project_rows(value, fleet_reading)
    if url.path == "/traffic-usage" and urllib.parse.parse_qs(url.query).get("view") in (["summary"], ["dashboard"]) and isinstance(value, dict):
        result = {"days": project_rows(value.get("days"), traffic_bucket)}
        if value.get("timezone") == "UTC" and matches(value.get("month"), r"[0-9]{4}-[0-9]{2}"):
            result.update(month=value["month"], timezone="UTC")
        return result
    path = url.path
    if path == "/openapi.json":
        if value != contract:
            raise Failure("contract_changed", recovery="download_management_skill")
        return contract
    if path == "/api-key" and isinstance(value, dict):
        operations = {method.upper() + " " + route: op for route, methods in contract["paths"].items() for method, op in methods.items() if op.get("x-api-key")}
        perms = {p for op in operations.values() for p in op["x-key-policy"].get("permissions", [])}
        perms.add("secrets.read")
        result = resource(value)
        for field, choices in (("endpoints", operations), ("permissions", perms)):
            result[field] = [v for v in value.get(field, []) if allowed(v, choices)]
        if allowed(value.get("mode"), {"read_only", "read_write"}):
            result["mode"] = value["mode"]
        return result
    if isinstance(value, dict):
        if path == "/ip-quality" and isinstance(value.get("records"), list):
            return {"records": project_rows(value["records"], quality_record),
                    "schedules": project_rows(value.get("schedules"), quality_record)}
        if path == "/ip-quality" or path.startswith("/ip-quality/schedules/"):
            return quality_record(value)
        if path == "/settings/web-access":
            return telemetry(value, booleans=("node_ip_only",), integers=("revision",))
        if path == "/dashboard/probes":
            if isinstance(value.get("pairs"), list):
                return {"pairs": project_rows(value["pairs"], dashboard_probe_pair)}
            return dashboard_probe_pair(value)
        probe = PROBE_PATH.fullmatch(path)
        if probe:
            if probe[1] == "history":
                return dashboard_probe_history(value)
            if probe[1] == "routes":
                return dashboard_probe_routes(value)
            if probe[1] in ("routes/trace", "routes/stop"):
                return probe_route_session(value)
            return dashboard_probe_pair(value)
        if path == "/panel-metrics":
            return panel_metrics(value)
    if path == "/network-diagnostics/records" and isinstance(value, dict):
        result = telemetry(value, integers=("total", "page", "limit"))
        for field in ("start_cursor", "end_cursor"):
            # Only echo the server's binary timestamp + diagnostic ID, never arbitrary text.
            cursor = value.get(field)
            if matches(cursor, r"[A-Za-z0-9_-]{38}"):
                boundary = base64.urlsafe_b64decode(cursor + "==")
                if re.fullmatch(rb"ndg_[0-9a-f]{16}", boundary[8:]):
                    result[field] = cursor
        result["dates"] = []
        for day in project_rows(value.get("dates"), lambda row: row):
            if matches(day.get("date"), r"[0-9]{4}-[0-9]{2}-[0-9]{2}") and type(day.get("count")) is int:
                current = {"date": day["date"], "count": day["count"]}
                if matches(day.get("membership"), r"[0-9a-f]{1,16}"):
                    current["membership"] = day["membership"]
                result["dates"].append(current)
        result["records"] = project_rows(value.get("records"), measurement_record)
        return result
    if path.startswith("/task-batches/"):
        return project_rows(value, batch_item)
    if isinstance(value, dict) and (path.startswith("/certificate-operations/") or path == "/certificates" and "id" in value
                                    or re.fullmatch(r"/certificates/crt_[0-9a-f]{16}/renew", path)):
        return certificate_receipt(value)
    if path == "/port-forward-instances":
        if isinstance(value, dict) and urllib.parse.parse_qs(url.query).get("view") == ["editor"]:
            return {"instances": project_rows(value.get("instances"), forward_step),
                    "targets": project_rows(value.get("targets"), forward_option)}
        return project_rows(value, forward_step)
    if path == "/port-forward-chains/preview" and isinstance(value, dict):
        result = {"changes": project_rows(value.get("changes"), lambda row: forward_step(row.get("node") or {})),
                  "references": project_rows(value.get("references"), forward_option)}
        if matches(value.get("plan_id"), r"[0-9a-f]{64}"):
            result["plan_id"] = value["plan_id"]
        return result
    if path.startswith("/port-forward-chains") and isinstance(value, dict):
        result = {"steps": project_rows(value.get("steps"), forward_step)}
        if matches(value.get("operation_id"), r"fwd_[0-9a-f]{16}"):
            result["operation_id"] = value["operation_id"]
        return result
    if path == "/port-forward-targets":
        return project_rows(value, forward_option)
    if re.fullmatch(r"/metrics/agt_[0-9a-f]{16}", path):
        return project_rows(value, node_metric_sample)
    if path == "/preferences/ui" and isinstance(value, dict):
        schema = contract["paths"]["/api/v1/preferences/ui"]["patch"]["requestBody"]["content"]["application/json"]["schema"]
        result = resource(value)
        pages = {}
        for page, spec in schema["properties"]["values"]["properties"].items():
            data = value.get("values", {}).get(page, {})
            for field, rule in spec["properties"].items():
                v = data.get(field)
                pattern = rule.get("pattern")
                if (type(v) is bool and rule.get("type") == "boolean"
                        or allowed(v, rule.get("enum", []))
                        or (rule.get("type") == "string" and allowed(pattern, SAFE_PREFERENCE_PATTERNS)
                            and matches(v, pattern) and len(v) <= rule["maxLength"])):
                    pages.setdefault(page, {})[field] = v
        result["values"] = pages
        return result
    if path.endswith("/tls-frontend/preview") and isinstance(value, dict):
        return preview(value)
    if (MIGRATE_PATH.fullmatch(path) or (TASK_PATH.fullmatch(path) and "/tls-migrations/" in path)) and isinstance(value, dict):
        return migration(value)
    if re.fullmatch(r"/agents/agt_[0-9a-f]{16}/tls-ports/[0-9]+", path) and isinstance(value, dict):
        result = resource(value)
        if type(value.get("visible_routes")) is int:
            result["visible_routes"] = value["visible_routes"]
        if allowed(value.get("state"), {"partial", "observed_free", "unconfirmed", "visible_in_use"}):
            result["state"] = value["state"]
        return result
    if isinstance(value, list):
        return [resource(v) for v in value]
    if isinstance(value, dict):
        result = resource(value)
        # Keep scoped identifiers and receipts even when a list is wrapped.
        for field in ("items", "orders", "grants", "bindings", "versions", "shares", "records", "schedules", "targets", "results"):
            if isinstance(value.get(field), list):
                result[field] = [resource(row) for row in value[field]]
        for field in ("config", "task", "certificate"):
            if isinstance(value.get(field), dict):
                result[field] = resource(value[field])
        return result
    return {}


def retry_seconds(value):
    if value is None:
        return 2
    try:
        if re.fullmatch(r"[0-9]{1,18}", value):
            return int(value)
        when = email.utils.parsedate_to_datetime(value)
        return max(0, math.ceil((when - datetime.datetime.now(datetime.timezone.utc)).total_seconds()))
    except (ValueError, OverflowError, TypeError):
        raise Failure("rate_limited", recovery="check_retry_after")


def fetch(opener, request, deadline):
    # urlopen's socket timeout applies separately to each read and excludes DNS.
    # A daemon thread bounds even a stalled resolver or trickling response.
    replies = queue.Queue(1)
    def run():
        try:
            try:
                response = opener.open(request, timeout=max(0.001, deadline - time.monotonic()))
            except urllib.error.HTTPError as err:
                response = err
            with response:
                size = RESPONSE_LIMIT if response.status < 400 else 65536
                data = response.read(size + 1)
                if len(data) > size:
                    if response.status < 400:
                        raise Failure("response_too_large")
                    data = b""
                media = request.get_header("Accept")
                if response.status < 300 and media != "application/json":
                    length = response.headers.get("Content-Length")
                    if (response.status != 200 or media != response.headers.get_content_type()
                            or (length is not None and (not length.isdecimal() or int(length) != len(data)))):
                        raise Failure("invalid_download_response")
                    value = data
                else:
                    try:
                        value = json.loads(data)
                    except (ValueError, UnicodeError, RecursionError):
                        value = None
                replies.put((response.status, response.headers, value))
        except Exception as error:
            replies.put(error)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise Failure("read_timeout")
    threading.Thread(target=run, daemon=True).start()
    try:
        answer = replies.get(timeout=remaining)
    except queue.Empty:
        raise Failure("read_timeout")
    if isinstance(answer, Failure):
        raise answer
    if isinstance(answer, Exception):
        reason = getattr(answer, "reason", answer)
        if isinstance(reason, socket.gaierror):
            raise Failure("dns_failure")
        if isinstance(reason, ssl.SSLCertVerificationError):
            raise Failure("tls_certificate_failure")
        if isinstance(reason, TimeoutError):
            raise Failure("read_timeout")
        raise Failure("connection_failure")
    return answer


def call(base, key, method, path, body, deadline, submission=None, accept="application/json"):
    url = target_url(base, path)
    headers = {"Authorization": "Bearer " + key, "Accept": accept, "Content-Type": "application/json",
               "User-Agent": "QControlHub-Manager/1.1"}
    if submission:
        headers["X-Config-Task-ID"] = submission
    request = urllib.request.Request(url, data=body, method=method, headers=headers)
    opener = urllib.request.build_opener(NoRedirect())
    for attempt in range(3):
        status, headers, value = fetch(opener, request, deadline)
        if 200 <= status < 300:
            if status == 204 and method == "POST" and path == "/tasks" and body:
                payload = json.loads(body)
                if isinstance(payload, dict) and payload.get("batch_id"):
                    return {"status": "skipped"}
            return value
        code = {400: "invalid_input", 401: "authentication_failed", 403: "permission_denied", 404: "target_missing",
                409: "conflict", 429: "rate_limited"}.get(status, "server_failure" if status >= 500 else "http_failure")
        detail = {"status": status}
        rid = headers.get("X-Request-ID") or (value.get("request_id") if isinstance(value, dict) else None)
        if isinstance(rid, str) and re.fullmatch(r"req_[0-9a-f]{16}", rid):
            detail["request_id"] = rid
        if isinstance(value, dict):
            for field in ("reason", "code"):
                if allowed(value.get(field), CODES):
                    detail[field] = value[field]
        if status == 429:
            wait = retry_seconds(headers.get("Retry-After"))
            detail["retry_after_seconds"] = wait
            if method == "GET" and attempt < 2 and wait < deadline - time.monotonic():
                time.sleep(wait)
                continue
        raise Failure(code, **detail)


def main():
    parser = SafeParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("method", choices=METHODS)
    parser.add_argument("path")
    sources = parser.add_mutually_exclusive_group()
    sources.add_argument("--stdin", action="store_true")
    sources.add_argument("--body-file")
    parser.add_argument("--field", help="read one authorized JSON scalar by JSON Pointer")
    parser.add_argument("--download", metavar="NEW_FILE", help="save a requested file or workspace client export")
    parser.add_argument("--wait", action="store_true", help="poll a task until terminal")
    parser.add_argument("--budget", type=float, default=60)
    args = parser.parse_args()
    missing = [name for name in ("QCH_API_BASE", "QCH_API_KEY") if not os.environ.get(name)]
    if missing:
        raise Failure("missing_environment", missing=missing)
    base, key = os.environ["QCH_API_BASE"], os.environ["QCH_API_KEY"]
    if not key.startswith("qch_key_") or any(c.isspace() for c in key):
        raise Failure("invalid_credential")
    if not math.isfinite(args.budget) or not 0 < args.budget <= 86400:
        raise Failure("invalid_budget")
    task = TASK_PATH.fullmatch(urllib.parse.urlsplit(args.path).path)
    if args.wait and not (args.method == "GET" and task):
        raise Failure("invalid_wait_target")
    body = read_body(args)
    spec = catalog()
    media = "application/json"
    if args.download is not None or args.field is not None:
        if args.field is not None and (not args.field.startswith("/") or re.search(r"~(?![01])", args.field)):
            raise Failure("invalid_field_pointer")
        if args.method != "GET" or args.wait:
            raise Failure("invalid_download_target")
        media = read_media(args.path, spec, args.field)
    deadline = time.monotonic() + args.budget
    submission = None
    if args.method == "POST" and SUBMISSION_PATH.fullmatch(args.path):
        submission = "tsk_" + secrets.token_hex(8)
    lookup = "/tasks/" + submission + "?view=status" if submission else None
    migrate = MIGRATE_PATH.fullmatch(args.path) if args.method == "POST" else None
    if migrate and body:
        data = json.loads(body)
        candidate = data.get("task_id") if isinstance(data, dict) else None
        if isinstance(candidate, str) and re.fullmatch(r"tsk_[0-9a-f]{16}", candidate):
            lookup = migrate[1] + "/tls-migrations/" + candidate
    receipt_lookup = None
    if args.method == "POST" and body:
        payload = json.loads(body)
        if isinstance(payload, dict):
            batch = payload.get("batch_id")
            agent = payload.get("agent_id")
            operation = payload.get("operation_id")
            if (re.fullmatch(r"/(?:tasks|configs/cfg_[0-9a-f]{16}/tasks)", args.path)
                    and matches(batch, r"[0-9a-f]{32}") and matches(agent, r"agt_[0-9a-f]{16}")):
                receipt_lookup = f"/task-batches/{batch}?agent_id={agent}"
            elif (re.fullmatch(r"/certificates(?:/crt_[0-9a-f]{16}/renew)?", args.path)
                  and matches(operation, r"[0-9a-f]{32}")):
                receipt_lookup = f"/certificate-operations/{operation}"
    last = None
    while True:
        try:
            write = args.method != "GET"
            limit = min(deadline, time.monotonic() + args.budget * 0.75) if write else deadline
            value = call(base, key, args.method, args.path, body, limit, submission, media)
            if receipt_lookup:
                if not isinstance(value, dict):
                    raise Failure("invalid_submission_response")
                if batch and args.path == "/tasks" and value.get("status") == "skipped":
                    return batch_item({"batch_id": batch, "agent_id": agent, "instance_id": "",
                                       "action": "upgrade-agent", "status": "skipped"})
                if batch and (value.get("agent_id") != agent or not matches(value.get("id"), r"tsk_[0-9a-f]{16}")):
                    raise Failure("invalid_submission_response")
                if args.path == "/certificates" and not matches(value.get("id"), r"crt_[0-9a-f]{16}"):
                    raise Failure("invalid_submission_response")
                if args.path.endswith("/renew") and (value.get("operation_id") != operation
                        or value.get("certificate_id") != args.path.split("/")[2]
                        or not matches(value.get("order_id"), r"cor_[0-9a-f]{16}")):
                    raise Failure("invalid_submission_response")
        except Failure as error:
            classification = error.result["classification"]
            uncertain = classification in ("connection_failure", "read_timeout", "server_failure", "response_too_large",
                                            "invalid_submission_response") or error.result.get("status") == 408
            if receipt_lookup and (uncertain or classification == "conflict"):
                # An original receipt need not correspond to the interrupted
                # inputs. Do not turn a conflict or transport error into success.
                try:
                    found = call(base, key, "GET", receipt_lookup, None, deadline)
                    error.result["receipt"] = project(receipt_lookup, found, spec)
                except Failure:
                    pass
            if write and uncertain:
                error.result["result"] = "unknown"
                if lookup:
                    expected = candidate if migrate else submission
                    error.result["task_id"] = expected
                    try:
                        found = call(base, key, "GET", lookup, None, deadline)
                        if isinstance(found, dict) and expected in (found.get("id"), found.get("submission_id"), found.get("task_id")):
                            return project(lookup, found, spec)
                    except Failure:
                        pass
            if classification == "conflict" and migrate:
                try:
                    selection = {k: data[k] for k in ("expected_instance_id", "target_mode", "expected_version")}
                    workspace = args.path.split("/server-inbounds/")[0]
                    latest = call(base, key, "GET", workspace, None, deadline)
                    selection["expected_version"] = latest["version"]
                    check = call(base, key, "POST", args.path.removesuffix("migrate") + "preview", json.dumps(selection).encode(), deadline)
                    error.result["preview"] = preview(check)
                    error.result["effect_present"] = not check["connection_interruption_possible"] and not check["blockers"]
                except (Failure, KeyError, ValueError, TypeError, AttributeError):
                    pass
            if classification == "conflict" and args.path == "/preferences/ui" and args.method == "PATCH":
                try:
                    latest = call(base, key, "GET", args.path, None, deadline)
                    patch = json.loads(body)["values"]
                    error.result.update(resource(latest))
                    error.result["effect_present"] = all(latest["values"].get(p, {}).get(k) == v for p, fields in patch.items() for k, v in fields.items())
                except (Failure, KeyError, ValueError, TypeError, AttributeError):
                    pass
            if args.wait and classification == "read_timeout" and last:
                raise Failure("pending", **last)
            if args.wait:
                error.result["task_id"] = task[1]
            raise
        if args.field is not None:
            value = selected_scalar(value, args.field)
            if args.download is None:
                if isinstance(value, str):
                    raise Failure("private_destination_required")
                return {"value": value}
            value = (value if isinstance(value, str) else json.dumps(value)).encode("utf-8")
        if args.download is not None:
            return save_download(args.download, value)
        result = project(args.path, value, spec)
        if not args.wait:
            return result
        state = result.get("state", result.get("status"))
        if result.get("task_id", result.get("id")) != task[1] or state not in STATES:
            raise Failure("invalid_task_response", task_id=task[1])
        if state == "succeeded":
            return result
        if state not in ("pending", "running", "verifying", "rolling_back"):
            raise Failure("task_failed", **result)
        print(json.dumps(result), file=sys.stderr, flush=True)
        last = result
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise Failure("pending", **last)
        time.sleep(min(remaining, 2))


if __name__ == "__main__":
    try:
        print(json.dumps(main(), ensure_ascii=False))
    except Failure as error:
        print(json.dumps(error.result), file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print('{"classification":"canceled"}', file=sys.stderr)
        sys.exit(130)
    except Exception:
        print('{"classification":"invalid_input_or_response"}', file=sys.stderr)
        sys.exit(2)
