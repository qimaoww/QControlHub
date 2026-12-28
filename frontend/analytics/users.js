import { actionMenu } from './action-menu.js';
import { bindPreferenceFields } from "./preferences.js";
import { summaryStrip } from "./summary-strip.js";
import { readRegion, loadingTable } from "./loading.js";
import { editUserAllocations } from "./user-allocations.js";
import { userPermissions, defaultPermissions, userActionRestriction } from "../modules/user-model.js";
import { filterbar, node, button, actions, stack, grid, section, table, statusBadge, field, muted, list, pathID, notice } from "./ui.js";
import { bytes } from "./traffic-format.js";
import { formatDate as date } from "./appearance.js";
import { patch } from "./live-dom.js";

export async function usersPage(ctx) {
  let users = [], loaded = false;
  const columns = ["用户", "角色", "状态", "节点 / 共享数", "共享额度使用", "最近登录", "操作"];
  const results = node("div", {}, loadingTable(columns, "用户"));
  const query = field("搜索用户", "query", "", { type: "search", placeholder: "用户名、显示名称或角色" });
  query.classList.add('a-user-search');
  let role = "", roleTouched = false;
  const counts = summaryStrip([["", "全部"], ["admin", "管理员"], ["user", "普通用户"]], value => {
    role = value; roleTouched = true; ctx.preferences?.patch("users", { role }); draw();
  });
  let refreshSequence = 0;
  async function refresh() { const sequence = ++refreshSequence, result = list(await ctx.api("/users")); if (ctx.current() && sequence === refreshSequence) { users = result; loaded = true; draw(); } }
  const pendingActions = new Set();
  async function accountAction(user, control, run) {
    if (!ctx.current() || control.disabled || pendingActions.has(user.id)) return;
    pendingActions.add(user.id); control.disabled = true;
    try { await run(); }
    catch (error) { if (ctx.current() && error.name !== "AbortError") ctx.announce(error.message, "error"); }
    finally { pendingActions.delete(user.id); control.disabled = false; if (ctx.current()) draw(); }
  }
  function edit(user = null) {
    const checks = userPermissions.map(([permission, label]) => field(label, `permission:${permission}`,
      user ? user.permissions?.includes(permission) : defaultPermissions.includes(permission), { type: "checkbox" }));
    const restriction = user?.role === "admin" ? userActionRestriction(user, ctx.session, "demote") : "";
    const role = field("角色", "role", user?.role || "user", { options: [["user", "普通用户"], ["admin", "管理员"]], disabled: Boolean(restriction), hint: restriction });
    const passwordField = field("密码", "password", "", { type: "password", autocomplete: "new-password", required: !user, minlength: 12, maxlength: 72,
      hint: user ? "留空保持当前密码" : "设置登录密码" });
    const permissionSection = node("details", { className: "a-disclosure" }, node("summary", {}, "账号权限"), node("div", { className: "a-disclosure-body a-grid" }, checks));
    const roleInput = role.querySelector("select");
    const sync = () => { ctx.visible(permissionSection, roleInput.value !== "admin"); };
    roleInput.addEventListener("change", sync);
    sync();
    const form = ctx.form([
      grid(field("用户名", "username", user?.username || "", { required: true, readonly: Boolean(user), maxlength: 64, pattern: "[A-Za-z0-9._\\-]+" }),
        field("显示名称", "display_name", user?.display_name || "", { maxlength: 100 })),
      grid(role, passwordField),
      permissionSection,
    ], user ? "保存用户" : "创建用户", async (values, element) => {
      const selectedRole = restriction ? user.role : values.role;
      if (user?.role === "admin" && selectedRole !== "admin") {
        await refresh();
        if (!ctx.current()) return;
        const latest = users.find(item => item.id === user.id);
        if (!latest) throw new Error('用户已不存在');
        const reason = userActionRestriction(latest, ctx.session, "demote");
        if (reason) throw new Error(reason);
      }
      const payload = {
        display_name: values.display_name, role: selectedRole, password: values.password,
        permissions: selectedRole === "admin" ? [] : userPermissions.filter(([permission]) => element.elements.namedItem(`permission:${permission}`).checked).map(([permission]) => permission),
        ...(!user ? { username: values.username, agent_isolation: selectedRole !== "admin" } : {}),
      };
      await ctx.api(user ? `/users/${pathID(user.id)}` : "/users", { method: user ? "PUT" : "POST", body: payload });
      if (!ctx.current()) return;
      ctx.setDirty(false);
      box.close();
      ctx.announce(user ? "用户已保存" : "用户已创建");
      await refresh();
    });
    form.classList.add("a-user-editor");
    form.addEventListener("input", () => ctx.setDirty(true));
    let changed = false;
    form.addEventListener("input", () => { changed = true; });
    form.dataset.sensitive = "";
    const box = ctx.dialog(user ? `编辑 ${user.username}` : "创建用户", form);
    box.onRequestClose = async () => {
      if (changed && !await ctx.confirm("放弃未保存的用户更改？", "放弃更改")) return;
      ctx.setDirty(false);
      box.close();
    };
  }
  function resetPassword(user) {
    const passwordField = field("新密码", "password", "", { type:"password", autofocus:true, autocomplete:"new-password", required:true, minlength:12, maxlength:72 });
    const repeatField = field("确认新密码", "password_repeat", "", { type:"password", autocomplete:"new-password", required:true });
    const password = passwordField.querySelector("input"), repeat = repeatField.querySelector("input");
    const validate = () => repeat.setCustomValidity(repeat.value && password.value !== repeat.value ? "两次输入的密码不一致。" : "");
    for (const input of [password,repeat]) input.addEventListener("input",validate);
    const form = ctx.form([passwordField,repeatField], "确认重置", async ({ password, password_repeat }) => {
        if (password !== password_repeat) throw new Error("两次输入的密码不一致。");
        await ctx.api(`/users/${pathID(user.id)}`, { method: "PUT", body: { password } });
        if (!ctx.current()) return;
        form.reset(); box.close(); ctx.announce("密码已重置"); await refresh();
      });
    form.dataset.sensitive = "";
    const box = ctx.dialog(`重置密码 · ${user.username}`, form, { size:"sm", glyph:"shield", surface:"a-password-reset" });
    box.addEventListener("close", () => form.reset(), { once: true });
  }
  function draw() {
    if (!loaded) return;
    const text = query.querySelector("input").value.toLowerCase();
    const admins = users.filter(user => user.role === "admin").length;
    counts.update({ "": users.length, admin: admins, user: users.length - admins }, role);
    const visible = users.filter(user => (!role || user.role === role) &&
      [user.username, user.display_name, user.role, user.role === "admin" ? "管理员" : "普通用户"].join(" ").toLowerCase().includes(text));
    const fresh = table(columns, visible.map(user => Object.assign([
      node("div", { className: "a-panel-identity" }, node("span", { className: "a-avatar", "aria-hidden":"true" }, user.username.slice(0,2).toUpperCase()),
        node("span", { className:"a-record-line", title:[user.username, user.display_name].filter(Boolean).join(' · ') },
          node("strong", {}, user.username), user.display_name && muted(user.display_name))), user.role === "admin" ? "管理员" : "普通用户",
      statusBadge(user.disabled ? "已停用" : "正常", user.disabled ? "" : "ok"),
      user.allocations ? `${user.allocations.owned_nodes} 自有 · ${user.allocations.shared_nodes} 共享` : "—",
      user.allocations?.shared_nodes ? `${bytes(user.allocations.used_bytes)} / ${user.allocations.has_unlimited ? "不限量" : bytes(user.allocations.limit_bytes)}` : "—",
      date(user.last_login_at),
      actions(button("编辑", () => edit(user), { disabled: pendingActions.has(user.id) }),
        user.role !== "admin" && button("共享资源", () => editUserAllocations(ctx, user), { disabled: pendingActions.has(user.id) }),
        actionMenu(`${user.username} 的账号操作`, [
        button("重置密码", () => resetPassword(user), { disabled: pendingActions.has(user.id) }),
        button(user.disabled ? "启用" : "停用", event => void accountAction(user, event.currentTarget, async () => {
          const reason = !user.disabled && userActionRestriction(user, ctx.session, "disable");
          if (reason) throw new Error(reason);
          if (!await ctx.confirm(`确定${user.disabled ? "启用" : "停用"}账号 ${user.username}？`, user.disabled ? "启用用户" : "停用用户", { tone: user.disabled ? "primary" : "danger", facts: [["账号", user.username], ["当前状态", user.disabled ? "已停用" : "正常"]] }) || !ctx.current()) return;
          await ctx.mutate(null, async () => {
            await refresh();
            if (!ctx.current()) return;
            const latest = users.find(item => item.id === user.id);
            if (!latest || latest.disabled !== user.disabled) return;
            const reason = !latest.disabled && userActionRestriction(latest, ctx.session, 'disable');
            if (reason) throw new Error(reason);
            try { await ctx.api(`/users/${pathID(user.id)}`, { method: "PUT", body: { disabled: !latest.disabled } }); }
            catch (error) { try { await refresh(); } catch {} throw error; }
            if (ctx.current()) await refresh();
          });
        }), { disabled: pendingActions.has(user.id) || !user.disabled && Boolean(userActionRestriction(user, ctx.session, "disable")), title: !user.disabled ? userActionRestriction(user, ctx.session, "disable") : "" }),
        button("永久删除", event => void accountAction(user, event.currentTarget, async () => {
          const reason = userActionRestriction(user, ctx.session, "delete");
          if (reason) throw new Error(reason);
          if (!await ctx.confirm(`永久删除 ${user.username}？账号与私有数据将删除，自有节点和主机资源转入管理员管理。`, "永久删除用户", { tone: "danger", facts: [["账号", user.username], ["显示名称", user.display_name || "—"]] }) || !ctx.current()) return;
          if (!await ctx.confirm("确认永久删除？此操作无法恢复。", "确认永久删除", { tone: "danger", facts: [["账号", user.username]] }) || !ctx.current()) return;
          await ctx.mutate(null, async () => {
            await refresh();
            if (!ctx.current()) return;
            const latest = users.find(item => item.id === user.id);
            if (!latest) return;
            const reason = userActionRestriction(latest, ctx.session, 'delete');
            if (reason) throw new Error(reason);
            try { await ctx.api(`/users/${pathID(user.id)}/purge`, { method: "POST" }); }
            catch (error) { try { await refresh(); } catch {} throw error; }
            if (!ctx.current()) return;
            ctx.state.data.userAllocationDrafts?.delete(user.id);
            ctx.state.data.userAllocationPending?.delete(user.id);
            ctx.announce("用户已永久删除");
            await refresh();
          });
        }), { tone: "danger", disabled: pendingActions.has(user.id) || Boolean(userActionRestriction(user, ctx.session, "delete")), title: userActionRestriction(user, ctx.session, "delete") })])),
    ], { id: user.id })), { label: "用户", rowKey: row => row.id });
    if (results.firstChild) patch(results.firstChild, fresh);
    else results.append(fresh);
  }
  const loading = readRegion(ctx, '用户', signal => ctx.api('/users', { signal }), value => { users = list(value); loaded = true; draw(); }, { view: results, clear() { users = []; loaded = true; draw(); } });
  void loading.load();
  query.querySelector("input").addEventListener("input", draw);
  ctx.pageActions(button("创建用户", () => edit(), { tone: "primary" }));
  ctx.onRefresh(loading.load);
  bindPreferenceFields(ctx, "users", [query], { restore: draw });
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current() || roleTouched) return;
    role = ctx.preferences.get("users").role || ""; draw();
  });
  const page = stack(filterbar(query, null, { summary: counts.element }), loading.element,
    section(null, results));
  page.classList.add('a-users-page');
  return page;
}
