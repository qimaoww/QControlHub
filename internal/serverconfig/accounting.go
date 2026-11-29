package serverconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const accountingPrefix = "qch-trf-"

// Charge generated entries as they are built. The persisted configuration
// still receives its exact size check after serialization.
type accountingOutputSize int

func (size *accountingOutputSize) add(n int) error {
	if n > core.MaxConfigBytes-int(*size) {
		return fmt.Errorf("expanded configuration exceeds %d bytes", core.MaxConfigBytes)
	}
	*size += accountingOutputSize(n)
	return nil
}

func (size *accountingOutputSize) addJSON(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return size.add(len(data))
}

type AccountingPort struct {
	User      string   `json:"user,omitempty"`
	Aliases   []string `json:"aliases,omitempty"`
	Port      int      `json:"port"`
	Inbound   string   `json:"inbound"`
	Outbounds []string `json:"outbounds,omitempty"`
	Mark      uint32   `json:"mark,omitempty"`
}

type AccountingPlan struct {
	Content string           `json:"-"`
	Source  string           `json:"source"`
	API     string           `json:"api,omitempty"`
	Ports   []AccountingPort `json:"ports"`
}

func accountingTag(port int, original string) string {
	sum := sha256.Sum256([]byte(original))
	return fmt.Sprintf("%s%d-%s", accountingPrefix, port, hex.EncodeToString(sum[:6]))
}

// PrepareAccounting retains original routes and inserts equivalent,
// inbound-constrained routes to independent outbound instances. Unknown
// routing shapes fail closed, rather than silently bypassing a custom route.
func PrepareAccounting(engine core.Engine, content string) (AccountingPlan, error) {
	return prepareAccounting(engine, content, false)
}

func prepareAccounting(engine core.Engine, content string, forceMarks bool) (AccountingPlan, error) {
	root, err := decodeAccountingRoot(engine, content)
	if err != nil {
		return AccountingPlan{}, err
	}
	if err := normalizeAccountingInbounds(engine, root); err != nil {
		return AccountingPlan{}, err
	}
	plan := AccountingPlan{Source: "core-api"}
	if engine == core.EngineShadowsocksRust {
		plan.Source = "nft-dual"
		if root["plugin"] != nil {
			return plan, fmt.Errorf("SS Rust plugin transport requires explicit accounting review")
		}
		_, entries, extended := shadowsocksRustExtendedEntries(root)
		if root["servers"] != nil && root["shadowsocks"] != nil || extended && (root["server"] != nil || root["server_port"] != nil) {
			return plan, fmt.Errorf("SS Rust accounting cannot combine root and server-array listeners")
		}
		for _, key := range []string{"manager_address", "local_address", "local_port"} {
			if root[key] != nil {
				return plan, fmt.Errorf("SS Rust %s can bypass fixed independent exits", key)
			}
		}
		if entries == nil {
			entries = []any{root}
		}
		seen := map[int]bool{}
		for _, raw := range entries {
			entry, _ := raw.(map[string]any)
			if entry["plugin"] != nil {
				return plan, fmt.Errorf("SS Rust plugin transport requires explicit accounting review")
			}
			port := trafficPortNumber(shadowsocksRustPort(entry))
			if port == 0 || seen[port] {
				return plan, fmt.Errorf("SS Rust accounting requires explicit server_port")
			}
			seen[port] = true
			mark := uint32(0x51430000) | uint32(port)
			if existing := entry["outbound_fwmark"]; existing != nil && intValue(existing) != 0 && uint32(intValue(existing)) != mark {
				return plan, fmt.Errorf("port %d already has an outbound mark", port)
			}
			if intValue(root["outbound_fwmark"]) != 0 && entry != nil && len(entries) > 1 {
				return plan, fmt.Errorf("global outbound mark must be reviewed before per-port accounting")
			}
			entry["outbound_fwmark"] = mark
			plan.Ports = append(plan.Ports, AccountingPort{Port: port, Mark: mark})
		}
	} else if engine == core.EngineMihomo {
		return prepareMihomoAccounting(root)
	} else if engine == core.EngineXray || engine == core.EngineSingBox {
		if err := prepareTaggedAccounting(engine, root, &plan, forceMarks); err != nil {
			return plan, err
		}
	} else {
		return plan, fmt.Errorf("unsupported accounting engine")
	}
	if len(plan.Ports) == 0 {
		return plan, fmt.Errorf("no attributable listeners")
	}
	value, err := json.MarshalIndent(root, "", "  ")
	plan.Content = string(value) + "\n"
	return plan, err
}
