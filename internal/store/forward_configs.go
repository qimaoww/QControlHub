package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

// Only the selected listener's public endpoint and identity cross the API.
// In particular the picker never needs a client profile or its credentials.
type ForwardOption struct {
	Transport    string                      `json:"transport,omitempty"`
	Next         *serverconfig.ForwardTarget `json:"next,omitempty"`
	Target       serverconfig.ForwardTarget  `json:"target"`
	AgentName    string                      `json:"agent_name"`
	AgentStatus  string                      `json:"agent_status"`
	RegionCode   string                      `json:"region_code"`
	ProtocolName string                      `json:"protocol_name"`
	Address      string                      `json:"address"`
	Port         int                         `json:"port"`
	Network      string                      `json:"network"`
}

type forwardHop struct {
	disabled    bool
	listen      string
	option      ForwardOption
	version     int
	next        *serverconfig.ForwardTarget
	nextAddress string
	nextPort    int
}

// Keep only fields that affect listener identity and routing. Credentials,
// client profiles and generated native configuration are not part of the index.
type forwardListener struct {
	// The first selectable listener carries the complete ordered native port
	// inventory, including disabled and non-selectable rows. Older readers
	// ignore this field; older indexes fall back to the source revision.
	NativePorts                           []int `json:",omitempty"`
	Disabled                              bool  `json:",omitempty"`
	Tag, Protocol, ProtocolName           string
	Transport, Listen, Network            string
	Port, DialPort                        int
	ClientAddress, TLSMode, TLSServerName string
	TLSEnabled                            bool
	Next                                  *serverconfig.ForwardTarget `json:",omitempty"`
	NextAddress                           string                      `json:",omitempty"`
	NextPort                              int                         `json:",omitempty"`
}

func projectForwardListeners(ctx context.Context, config core.Config, state serverconfig.ManagedState, metadata map[string]string) ([]forwardListener, error) {
	inventory, err := serverconfig.DiscoverNativeInbounds(config.Engine, config.Content)
	if err != nil {
		// Unsupported native configurations have no selectable listeners.
		return nil, nil
	}
	// An explicit empty array means discovery succeeded with no native
	// entries. Legacy null indexes and unselectable ports still require the
	// source revision; neither proves that every port is free.
	if len(inventory) == 0 {
		return []forwardListener{}, nil
	}
	inputs := serverconfig.ParseAll(config.Engine, config.Content)
	projection := serverconfig.InboundProjection(inputs)
	disabled := make(map[serverconfig.ManagedResource]bool, len(state.Disabled))
	for _, ref := range state.Disabled {
		disabled[ref] = true
	}
	var listeners []forwardListener
	for _, row := range inventory {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if row.Port < 1 || row.TargetTag == "" {
			continue
		}
		input := serverconfig.Input{Tag: row.TargetTag, Port: row.Port, Listen: row.Listen, Protocol: row.ProtocolLabel}
		name := row.ProtocolLabel
		if index := projection(row); index != nil {
			input = inputs[*index]
			if err := serverconfig.ApplyClientMetadata(&input, metadata[row.TargetTag]); err != nil {
				continue
			}
			if protocol, ok := serverconfig.FindProtocol(config.Engine, input.Protocol); ok {
				name = protocol.Name
			}
		}
		port := input.ClientDialPort()
		if port < 1 || port > 65535 || input.Protocol == "" {
			continue
		}
		network := "tcp,udp"
		if row.Network == "TCP" || row.Network == "UDP" {
			network = strings.ToLower(row.Network)
		}
		if input.Protocol == serverconfig.ProtocolPortForward {
			network = input.Network
		}
		listeners = append(listeners, forwardListener{
			Disabled: disabled[serverconfig.ManagedResource{Section: row.Section, Tag: row.TargetTag}],
			Tag:      row.TargetTag, Protocol: input.Protocol, ProtocolName: name, Transport: input.Transport,
			Listen: input.Listen, Network: network, Port: row.Port, DialPort: port, ClientAddress: input.ClientAddress,
			TLSMode: input.TLSMode, TLSServerName: input.TLSServerName, TLSEnabled: input.TLSEnabled,
			Next: input.ForwardTarget, NextAddress: input.TargetAddress, NextPort: input.TargetPort,
		})
	}
	if len(listeners) > 0 {
		for _, row := range inventory {
			if row.Port != 0 {
				listeners[0].NativePorts = append(listeners[0].NativePorts, row.Port)
			}
		}
	}
	return listeners, nil
}

func (s *Store) indexForwardListeners(ctx context.Context, tx pgx.Tx, config core.Config) error {
	state, err := s.configManagementStateTx(ctx, tx, config.ID, config.Version)
	if err != nil {
		return err
	}
	metadata, err := s.configClientMetadataTx(ctx, tx, config.ID, config.Version)
	if err != nil {
		return err
	}
	listeners, err := projectForwardListeners(ctx, config, state, metadata)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(listeners)
	if err != nil {
		return err
	}
	encrypted, err := s.encryptContent(string(raw))
	if err != nil {
		return err
	}
	// Only store candidate port numbers, never addresses, tags or routes.
	// Local connections use native ports; public ones use dial overrides.
	ports := make([]int, 0, 2*len(listeners))
	for _, listener := range listeners {
		ports = append(ports, listener.Port, listener.DialPort)
	}
	slices.Sort(ports)
	_, err = tx.Exec(ctx, `INSERT INTO config_forward_inventory(config_id,config_version,content,socket_version,socket_ports)
		VALUES ($1,$2,$3,$2,$4) ON CONFLICT(config_id) DO UPDATE SET config_version=excluded.config_version,
		content=excluded.content,socket_version=excluded.socket_version,socket_ports=excluded.socket_ports`,
		config.ID, config.Version, encrypted, slices.Compact(ports))
	return err
}

func (s *Store) forwardListeners(ctx context.Context, config core.Config, cached, state string, metadata map[string]string) ([]forwardListener, error) {
	if cached != "" {
		raw, err := s.decryptContent(cached)
		if err != nil {
			return nil, err
		}
		var listeners []forwardListener
		if err := json.Unmarshal([]byte(raw), &listeners); err != nil {
			return nil, err
		}
		return listeners, nil
	}
	// Older and restored revisions may not have a projection. Never reuse
	// a projection from another version, nor mutate the DB in a picker GET.
	var err error
	if config.Content, err = s.decryptContent(config.Content); err != nil {
		return nil, err
	}
	var management serverconfig.ManagedState
	if state != "" {
		if state, err = s.decryptContent(state); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(state), &management); err != nil {
			return nil, err
		}
	}
	for tag, ciphertext := range metadata {
		if metadata[tag], err = s.decryptContent(ciphertext); err != nil {
			return nil, err
		}
	}
	return projectForwardListeners(ctx, config, management, metadata)
}

// When editing an inactive listener, verify its newly submitted binding even
// though it is absent from the compiled runtime and from the target picker.
type forwardSelection struct {
	configID, tag string
	target        *serverconfig.ForwardTarget
}

type forwardCandidates struct {
	ids    []string
	ports  []int
	loaded map[string]bool
}

// A nil ID slice means the full picker. Validation supplies a non-nil
// frontier and checks all unknown/legacy inventories for manual sockets.
func (s *Store) forwardHops(ctx context.Context, tx requestExecutor, candidates forwardCandidates, edit *forwardSelection, picker *[]ForwardConfig) ([]forwardHop, error) {
	args := []any{scopeForConfig(ctx).OwnerID, candidates.ids, candidates.ports, slices.Collect(maps.Keys(candidates.loaded))}
	where := workspaceOwnerClause(ctx, "c.owner_id", &args) + agentEngineAccessClause(ctx, "c.agent_id", "c.engine", &args)
	rows, err := tx.Query(ctx, `SELECT c.id,c.agent_id,c.engine,c.version,COALESCE(f.content,''),
		CASE WHEN f.config_id IS NULL THEN c.content ELSE '' END, COALESCE(m.content,''),
		CASE WHEN f.config_id IS NULL THEN (SELECT jsonb_object_agg(profile_tag,content) FROM config_client_metadata
			WHERE config_id=c.id AND config_version=c.version) END,
		(SELECT jsonb_object_agg(label,value) FROM config_client_preferences WHERE config_id=c.id),
		a.owner_id,a.labels,a.observed_public_ip,ls.metrics,COALESCE(sh.id,'')
		FROM configs c JOIN agents a ON a.id=c.agent_id AND a.revoked_at IS NULL
		LEFT JOIN agent_live_state ls ON ls.agent_id=a.id
		LEFT JOIN agent_shares sh ON sh.agent_id=a.id AND sh.user_id=$1 AND sh.enabled AND sh.status='accepted'
		LEFT JOIN config_forward_inventory f ON f.config_id=c.id AND f.config_version=c.version
		LEFT JOIN config_management_states m ON f.config_id IS NULL AND m.config_id=c.id AND m.config_version=c.version
		WHERE c.deleted_at IS NULL AND ($4::text[] IS NULL OR c.id<>ALL($4))
		AND ($2::text[] IS NULL OR c.id=ANY($2) OR (cardinality($3::int[])>0 AND
			(f.socket_version IS DISTINCT FROM c.version OR f.socket_ports IS NULL OR f.socket_ports && $3)))`+where+` ORDER BY a.name,c.agent_id,c.engine`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hops []forwardHop
	matched := false
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var c core.Config
		var agent core.Agent
		var cached, state, observed, instance string
		var metrics []byte
		var metadata, preferences map[string]string
		if err := rows.Scan(&c.ID, &c.AgentID, &c.Engine, &c.Version, &cached, &c.Content, &state, &metadata, &preferences,
			&agent.OwnerID, &agent.Labels, &observed, &metrics, &instance); err != nil {
			return nil, err
		}
		if candidates.loaded != nil {
			// Empty and disabled legacy inventories have no resulting hops,
			// but later manual batches must not decrypt them again.
			candidates.loaded[c.ID] = true
		}
		agent.ID = c.AgentID
		if err := decodeAgentMetrics(metrics, observed, &agent.Metrics); err != nil {
			return nil, err
		}
		scopeAgentPresentation(ctx, &agent)
		if agent.CanManage {
			instance = ""
		}
		listeners, err := s.forwardListeners(ctx, c, cached, state, metadata)
		if err != nil {
			return nil, err
		}
		if picker != nil {
			*picker = append(*picker, forwardPickerConfig(c, listeners))
		}
		labels := serverconfig.CloneClientLabels(agent.Labels, preferences)
		addresses := serverconfig.ClientAddressCandidates(agent)
		for _, listener := range listeners {
			if edit != nil && edit.configID == c.ID && edit.tag == listener.Tag {
				if listener.Next == nil || *listener.Next != *edit.target {
					return nil, errForwardStale
				}
				matched = true
			} else if listener.Disabled {
				continue
			}
			input := serverconfig.Input{Listen: listener.Listen, Port: listener.Port, Protocol: listener.Protocol, ClientAddress: listener.ClientAddress,
				TLSMode: listener.TLSMode, TLSServerName: listener.TLSServerName, TLSEnabled: listener.TLSEnabled}
			address, _, _ := serverconfig.ClientDialAddress(c.Engine, input, addresses, labels)
			address, _ = serverconfig.NormalizeClientAddress(address)
			target := serverconfig.ForwardTarget{
				AgentID: c.AgentID, ConfigID: c.ID, Engine: c.Engine, InstanceID: instance,
				Tag: listener.Tag, Port: listener.Port, Protocol: listener.Protocol,
			}
			option := ForwardOption{
				Target: target, ProtocolName: listener.ProtocolName, Transport: listener.Transport,
				Address: address, Port: listener.DialPort, Network: listener.Network,
			}
			hops = append(hops, forwardHop{
				option: option, disabled: listener.Disabled, listen: listener.Listen, version: c.Version,
				next: listener.Next, nextAddress: listener.NextAddress, nextPort: listener.NextPort,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if edit != nil && !matched {
		return nil, errForwardStale
	}
	return hops, nil
}

func (s *Store) ForwardOptions(ctx context.Context) ([]ForwardOption, error) {
	hops, err := s.forwardHops(ctx, s.pool, forwardCandidates{}, nil, nil)
	if err != nil {
		return nil, err
	}
	return visibleForwardOptions(hops), nil
}

func visibleForwardOptions(hops []forwardHop) []ForwardOption {
	visible := make(map[serverconfig.ForwardTarget]bool, len(hops))
	for _, hop := range hops {
		visible[hop.option.Target] = hop.option.Address != ""
	}
	options := make([]ForwardOption, 0, len(hops))
	for _, hop := range hops {
		if hop.option.Address == "" {
			continue
		}
		if hop.next != nil && visible[*hop.next] {
			hop.option.Next = hop.next
		}
		options = append(options, hop.option)
	}
	return options
}

// Draft composition needs the native configuration of the edited workspaces
// only. All other listeners are resolved through their versioned projections.
type ForwardConfig struct {
	NativePorts []int
	Config      core.Config
	Preferences map[string]string
}

func forwardPickerConfig(config core.Config, listeners []forwardListener) ForwardConfig {
	config.Content = ""
	item := ForwardConfig{Config: config}
	if len(listeners) > 0 {
		item.NativePorts = listeners[0].NativePorts
	} else if listeners != nil {
		item.NativePorts = []int{}
	}
	return item
}

// The editor needs both lists. Derive them from the same authorized rows
// and decrypt each indexed revision once, including empty workspaces.
func (s *Store) ForwardEditor(ctx context.Context) ([]core.Agent, []ForwardConfig, []ForwardOption, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	ctx = context.WithValue(ctx, requestTransactionKey{}, tx)
	agents, err := s.ListAgents(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	var configs []ForwardConfig
	hops, err := s.forwardHops(ctx, tx, forwardCandidates{}, nil, &configs)
	if err != nil {
		return nil, nil, nil, err
	}
	configs, err = s.completeForwardPicker(ctx, configs)
	if err != nil {
		return nil, nil, nil, err
	}
	return agents, configs, visibleForwardOptions(hops), nil
}

// ForwardInstanceConfigs is the read-only picker path. Never read the body of
// an indexed workspace. For legacy indexes, resolve all missing agents together
// and reject a revision change between the two reads instead of mixing versions.
func (s *Store) ForwardInstanceConfigs(ctx context.Context) ([]ForwardConfig, error) {
	var args []any
	where := workspaceOwnerClause(ctx, "c.owner_id", &args) + agentEngineAccessClause(ctx, "c.agent_id", "c.engine", &args)
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.agent_id,c.engine,c.version,COALESCE(f.content,'')
		FROM configs c JOIN agents a ON a.id=c.agent_id AND a.revoked_at IS NULL
		LEFT JOIN config_forward_inventory f ON f.config_id=c.id AND f.config_version=c.version
		WHERE c.deleted_at IS NULL`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ForwardConfig
	for rows.Next() {
		var item ForwardConfig
		c := &item.Config
		var encrypted string
		if err := rows.Scan(&c.ID, &c.AgentID, &c.Engine, &c.Version, &encrypted); err != nil {
			return nil, err
		}
		if encrypted != "" {
			listeners, err := s.forwardListeners(ctx, *c, encrypted, "", nil)
			if err != nil {
				return nil, err
			}
			item = forwardPickerConfig(*c, listeners)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.completeForwardPicker(ctx, result)
}

func (s *Store) completeForwardPicker(ctx context.Context, result []ForwardConfig) ([]ForwardConfig, error) {
	var missing []string
	for _, item := range result {
		if item.NativePorts == nil {
			missing = append(missing, item.Config.ID)
		}
	}
	if len(missing) == 0 {
		return result, nil
	}
	legacy, err := s.forwardConfigs(ctx, nil, missing)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]core.Config, len(legacy))
	for _, item := range legacy {
		byID[item.Config.ID] = item.Config
	}
	for i, item := range result {
		if item.NativePorts != nil {
			continue
		}
		c, ok := byID[item.Config.ID]
		if !ok || c.Version != item.Config.Version || c.AgentID != item.Config.AgentID || c.Engine != item.Config.Engine {
			return nil, ErrConflict
		}
		result[i].Config = c
	}
	return result, nil
}

func (s *Store) ForwardConfigs(ctx context.Context, agentIDs ...string) ([]ForwardConfig, error) {
	if len(agentIDs) == 0 {
		agentIDs = nil
	}
	return s.forwardConfigs(ctx, agentIDs, nil)
}

func (s *Store) forwardConfigs(ctx context.Context, agentIDs, configIDs []string) ([]ForwardConfig, error) {
	args := []any{agentIDs, configIDs}
	where := workspaceOwnerClause(ctx, "c.owner_id", &args) + agentEngineAccessClause(ctx, "c.agent_id", "c.engine", &args)
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.agent_id,c.engine,c.version,c.owner_id,c.name,c.description,c.content,
 (SELECT jsonb_object_agg(label,value) FROM config_client_preferences WHERE config_id=c.id)
 FROM configs c JOIN agents a ON a.id=c.agent_id AND a.revoked_at IS NULL
 WHERE c.deleted_at IS NULL AND ($1::text[] IS NULL OR c.agent_id=ANY($1)) AND ($2::text[] IS NULL OR c.id=ANY($2))`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []ForwardConfig
	for rows.Next() {
		var item ForwardConfig
		c := &item.Config
		if err := rows.Scan(&c.ID, &c.AgentID, &c.Engine, &c.Version, &c.OwnerID, &c.Name, &c.Description, &c.Content, &item.Preferences); err != nil {
			return nil, err
		}
		if c.Content, err = s.decryptContent(c.Content); err != nil {
			return nil, err
		}
		configs = append(configs, item)
	}
	return configs, rows.Err()
}
