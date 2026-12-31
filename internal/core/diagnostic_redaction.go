package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

var diagnosticCredentialKey = regexp.MustCompile(`(?i)(?:^auth$|^pass$|^psk$|password|passwd|passphrase|private[-_]?key|pre[-_]?shared[-_]?key|secret|token|credential|authorization|cookie|api[-_]?key|webhook[-_]?url|sudoku[-_]?client[-_]?key|decryption|mldsa65[-_]?seed|short[-_]?ids?|uuid|^authentication$)`)
var diagnosticBearer = regexp.MustCompile(`(?i)\bBearer\s+[a-z0-9._~+/=-]+`)
var diagnosticAPIKey = regexp.MustCompile(`qch_key_[A-Za-z0-9_-]{43}`)
var diagnosticUUID = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
var diagnosticURLCredentials = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^\s/@]+@`)
var diagnosticURLSecret = regexp.MustCompile(`(?i)([?&](?:token|key|api_key|secret|password|access_token)=)[^\s&#"']+`)
var diagnosticAssignments = regexp.MustCompile(`(?im)((?:["']?(?:pass|password|passwd|passphrase|private[-_]?key|pre[-_]?shared[-_]?key|psk|key|decryption|secret|token|api[-_]?key|webhook[-_]?url|authorization|cookie|uuid|mldsa65[-_]?seed)["']?)\s*[:=]\s*)(?:\[redacted(?: private PEM)?\]|"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;\}\]]+)`)
var diagnosticCredentialContainers = regexp.MustCompile(`(?im)["']?(?:passwords?|private[-_]?keys?|secrets?|tokens?|credentials?|short[-_]?ids?)["']?\s*[:=]\s*([\[{])`)

// A text diagnostic can contain a credential array even when the whole log
// is not a JSON document. Mask the value without dropping surrounding causes.
func redactDiagnosticContainers(value string) string {
	indices := diagnosticCredentialContainers.FindAllStringSubmatchIndex(value, -1)
	for i := len(indices) - 1; i >= 0; i-- {
		start := indices[i][2]
		if strings.HasPrefix(value[start:], "[redacted") {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(value[start:]))
		decoder.UseNumber()
		var container any
		if decoder.Decode(&container) != nil {
			// An incomplete credential container has no safe ending to infer.
			value = value[:start] + "[redacted: incomplete credential container]"
			continue
		}
		safe, err := json.Marshal(redactCredentialShape(container, 0))
		if err == nil {
			value = value[:start] + string(safe) + value[start+int(decoder.InputOffset()):]
		}
	}
	return value
}

// RedactDiagnosticValue preserves resource IDs, versions, structure and error
// context. Serialized configuration/fragment/file strings are parsed as JSON
// or YAML before fallback text redaction, including arrays of credentials.
func RedactDiagnosticValue(value any) any {
	return redactDiagnosticValue(context.Background(), value, 0)
}

// RedactDiagnosticValueContext stops walking a response when its read expires.
// Never return a partially redacted value to a caller.
func RedactDiagnosticValueContext(ctx context.Context, value any) (any, error) {
	safe := redactDiagnosticValue(ctx, value, 0)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return safe, nil
}

func redactDiagnosticValue(ctx context.Context, value any, depth int) any {
	if ctx.Err() != nil {
		return nil
	}
	if depth > 64 {
		return "[redacted: nesting limit]"
	}
	switch v := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		for key, item := range v {
			if ctx.Err() != nil {
				return nil
			}
			users, userMap := item.(map[string]any)
			if diagnosticCredentialKey.MatchString(key) || (key == "key" && v["type"] == "sudoku") {
				result[key] = redactCredentialShape(item, depth+1)
			} else if key == "users" && userMap {
				result[key] = redactDiagnosticUserMap(users, depth+1)
			} else {
				result[key] = redactDiagnosticValue(ctx, item, depth+1)
				if key == "clients" || key == "users" {
					redactDiagnosticClientIDs(result[key])
				}
			}
		}
		// Private credential sidecars may use an unlabelled scalar content field.
		if path, ok := v["path"].(string); ok && (strings.HasSuffix(path, ".key") || strings.Contains(strings.ToLower(path), "private")) {
			if _, has := result["content"]; has {
				result["content"] = "[redacted]"
			}
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			if ctx.Err() != nil {
				return nil
			}
			result[i] = redactDiagnosticValue(ctx, item, depth+1)
		}
		return result
	case string:
		var structured any
		trimmed := strings.TrimSpace(v)
		if len(trimmed) > 1 && (trimmed[0] == '{' || trimmed[0] == '[') {
			d := json.NewDecoder(strings.NewReader(v))
			d.UseNumber()
			if d.Decode(&structured) == nil {
				b, err := json.Marshal(redactDiagnosticValue(ctx, structured, depth+1))
				if err == nil {
					return string(b)
				}
			}
		}
		// Only parse mappings/sequences; plain log messages stay plain text.
		var document yaml.Node
		if mayBeDiagnosticYAML(trimmed) && yaml.Unmarshal([]byte(v), &document) == nil && len(document.Content) == 1 && (document.Content[0].Kind == yaml.MappingNode || document.Content[0].Kind == yaml.SequenceNode) {
			redactDiagnosticYAML(document.Content[0], depth+1)
			var output bytes.Buffer
			e := yaml.NewEncoder(&output)
			e.SetIndent(2)
			if e.Encode(document.Content[0]) == nil {
				_ = e.Close()
				return output.String()
			}
		}
		return RedactDiagnostic(v)
	default:
		return value
	}
}

// A single plain scalar such as an IP:port log line or timestamp cannot be
// a YAML collection without a mapping separator. Keep the parser for all
// ambiguous input; plain text still goes through the credential redactor.
func mayBeDiagnosticYAML(value string) bool {
	if !strings.Contains(value, ":") {
		return strings.HasPrefix(value, "- ")
	}
	first := value[0]
	plain := first >= '0' && first <= '9' || first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z'
	return !plain || strings.Contains(value, ": ") || strings.Contains(value, ":\t") || strings.HasSuffix(value, ":") ||
		strings.ContainsAny(value, "\r\n") || strings.Contains(value, "\u0085") || strings.Contains(value, "\u2028") || strings.Contains(value, "\u2029")
}

// Mihomo Hy2/AnyTLS/Mieru use username:password dictionaries; TUIC uses
// UUID:password dictionaries. UUID keys are credentials, not resource IDs.
func diagnosticUserKey(key string) string {
	if RedactDiagnostic(key) == key {
		return key
	}
	digest := sha256.Sum256([]byte(key))
	return fmt.Sprintf("[redacted user %x]", digest[:8])
}

func redactDiagnosticUserMap(value map[string]any, depth int) any {
	result := make(map[string]any, len(value))
	for key, item := range value {
		result[diagnosticUserKey(key)] = redactCredentialShape(item, depth+1)
	}
	return result
}
func redactDiagnosticClientIDs(value any) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			redactDiagnosticClientIDs(item)
		}
	case map[string]any:
		if _, ok := v["id"]; ok {
			v["id"] = "[redacted]"
		}
	}
}
func redactCredentialShape(value any, depth int) any {
	if depth > 64 {
		return "[redacted: nesting limit]"
	}
	switch v := value.(type) {
	case []any:
		r := make([]any, len(v))
		for i, x := range v {
			r[i] = redactCredentialShape(x, depth+1)
		}
		return r
	case map[string]any:
		r := map[string]any{}
		for k, x := range v {
			r[k] = redactCredentialShape(x, depth+1)
		}
		return r
	case nil:
		return nil
	default:
		return "[redacted]"
	}
}
func redactDiagnosticYAML(n *yaml.Node, depth int) {
	n.Anchor = ""
	n.HeadComment = ""
	n.LineComment = ""
	n.FootComment = ""
	if depth > 64 {
		n.Kind = yaml.ScalarNode
		n.Tag = "!!str"
		n.Value = "[redacted: nesting limit]"
		n.Content = nil
		return
	}
	if n.Kind == yaml.AliasNode {
		n.Kind = yaml.ScalarNode
		n.Tag = "!!str"
		n.Value = "[redacted alias]"
		n.Alias = nil
		return
	}
	if n.Kind == yaml.MappingNode {
		protocol := ""
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "type" {
				protocol = n.Content[i+1].Value
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			n.Content[i].HeadComment = ""
			n.Content[i].LineComment = ""
			n.Content[i].FootComment = ""
			n.Content[i].Anchor = ""
			if diagnosticCredentialKey.MatchString(n.Content[i].Value) || (n.Content[i].Value == "key" && protocol == "sudoku") {
				redactYAMLCredential(n.Content[i+1])
			} else if n.Content[i].Value == "users" && n.Content[i+1].Kind == yaml.MappingNode {
				users := n.Content[i+1]
				redactDiagnosticYAML(users, depth+1)
				for j := 0; j+1 < len(users.Content); j += 2 {
					users.Content[j].Value = diagnosticUserKey(users.Content[j].Value)
					redactYAMLCredential(users.Content[j+1])
				}
			} else {
				redactDiagnosticYAML(n.Content[i+1], depth+1)
				if n.Content[i].Value == "clients" || n.Content[i].Value == "users" {
					redactYAMLClientIDs(n.Content[i+1])
				}
			}
		}
	} else if n.Kind == yaml.SequenceNode {
		for _, child := range n.Content {
			redactDiagnosticYAML(child, depth+1)
		}
	} else if n.Tag == "!!str" {
		n.Value = RedactDiagnostic(n.Value)
	}
}
func redactYAMLCredential(n *yaml.Node) {
	n.Anchor = ""
	n.Kind = yaml.ScalarNode
	n.Tag = "!!str"
	n.Value = "[redacted]"
	n.Content = nil
	n.Alias = nil
	n.HeadComment = ""
	n.LineComment = ""
	n.FootComment = ""
}

func redactYAMLClientIDs(n *yaml.Node) {
	if n.Kind == yaml.SequenceNode {
		for _, item := range n.Content {
			redactYAMLClientIDs(item)
		}
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "id" {
				redactYAMLCredential(n.Content[i+1])
			}
		}
	}
}
