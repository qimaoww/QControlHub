package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

type forwardSocket struct {
	agent, address, network string
	port                    int
}

type forwardGraph struct {
	byTarget map[serverconfig.ForwardTarget]forwardHop
	bySocket map[forwardSocket]*serverconfig.ForwardTarget
}

func (g forwardGraph) addSocket(key forwardSocket, target *serverconfig.ForwardTarget) {
	// A manual destination is not an identity. An ambiguous public
	// endpoint may be a load balancer; never silently pick a listener.
	if previous, exists := g.bySocket[key]; exists && previous != target {
		g.bySocket[key] = nil
		return
	}
	g.bySocket[key] = target
}

func newForwardGraph(ctx context.Context, hops []forwardHop) (forwardGraph, error) {
	g := forwardGraph{
		byTarget: make(map[serverconfig.ForwardTarget]forwardHop, len(hops)),
		bySocket: make(map[forwardSocket]*serverconfig.ForwardTarget),
	}
	for i := range hops {
		if err := ctx.Err(); err != nil {
			return g, err
		}
		o := &hops[i].option
		g.byTarget[o.Target] = hops[i]
		if hops[i].disabled {
			continue
		}
		listen := hops[i].listen
		if ip := net.ParseIP(listen); ip != nil {
			listen = ip.String()
		}
		for _, network := range strings.Split(o.Network, ",") {
			if o.Address != "" && o.Address != "localhost" && !net.ParseIP(o.Address).IsLoopback() {
				g.addSocket(forwardSocket{"", o.Address, network, o.Port}, &o.Target)
			}
			if listen == "" {
				continue
			}
			// A local connection uses the native port, not a public client override.
			local := forwardSocket{o.Target.AgentID, listen, network, o.Target.Port}
			g.addSocket(local, &o.Target)
			switch listen {
			case "0.0.0.0", "::", "127.0.0.1", "::1":
				local.address = "localhost"
				g.addSocket(local, &o.Target)
			case "localhost":
				for _, address := range []string{"127.0.0.1", "::1"} {
					local.address = address
					g.addSocket(local, &o.Target)
				}
			}
		}
	}
	return g, nil
}

func (g forwardGraph) manualTarget(agent, address, network string, port int) *serverconfig.ForwardTarget {
	key := forwardSocket{agent, address, network, port}
	if target, exists := g.bySocket[key]; exists {
		return target
	}
	if address == "localhost" {
		return nil
	}
	// Wildcard binds cover local loopback on the same host and family only.
	if ip := net.ParseIP(address); ip.IsLoopback() {
		key.address = "::"
		if ip.To4() != nil {
			key.address = "0.0.0.0"
		}
		return g.bySocket[key]
	}
	key.agent = ""
	return g.bySocket[key]
}

var errForwardStale = fmt.Errorf("%w: 转发目标已变化或不可用，请重新选择", ErrConflict)

// Walk each transport separately. An explicit hop is never reinterpreted as
// a manual destination when its identity or its saved dial address is stale.
func (g forwardGraph) dependencies(ctx context.Context, sources map[string]int) (map[string]int, error) {
	versions := make(map[string]int)
	for _, network := range []string{"tcp", "udp"} {
		done := make(map[serverconfig.ForwardTarget]bool)
		for root, first := range g.byTarget {
			if _, ok := sources[root.ConfigID]; !ok || root.Protocol != serverconfig.ProtocolPortForward || !strings.Contains(first.option.Network, network) || done[root] {
				continue
			}
			seen := make(map[serverconfig.ForwardTarget]bool)
			for current := root; !done[current]; {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if seen[current] {
					return nil, fmt.Errorf("%w: 转发链不能指向自身或形成循环", ErrInvalid)
				}
				seen[current] = true
				hop := g.byTarget[current]
				versions[current.ConfigID] = hop.version
				if current.Protocol != serverconfig.ProtocolPortForward {
					break
				}
				address, _ := serverconfig.NormalizeClientAddress(hop.nextAddress)
				target := hop.next
				if target == nil {
					target = g.manualTarget(current.AgentID, address, network, hop.nextPort)
					if target == nil {
						break
					}
				}
				// The edited listener may have changed protocol or tag, so
				// a reference back to its old identity is still a cycle.
				if target.ConfigID == root.ConfigID && (target.Tag == root.Tag || target.Port == root.Port) {
					return nil, fmt.Errorf("%w: 转发链不能指向自身或形成循环", ErrInvalid)
				}
				next, ok := g.byTarget[*target]
				if !ok || next.disabled || (hop.next != nil && (address == "" || next.option.Address != address || next.option.Port != hop.nextPort)) {
					return nil, errForwardStale
				}
				if !strings.Contains(next.option.Network, network) {
					return nil, fmt.Errorf("%w: 所选网络与转发链的目标入站不兼容", ErrInvalid)
				}
				current = *target
			}
			for target := range seen {
				done[target] = true
			}
		}
	}
	for source, version := range sources {
		if value, ok := versions[source]; !ok || value != version {
			return nil, errForwardStale
		}
	}
	return versions, nil
}

// Preview adds ephemeral identities for unsaved listeners to the same graph
// used on commit. A manual leg may point back to a proposed socket via one
// or more existing relays. Only explicit references are exposed in the UI.
func (s *Store) PreviewForwardTargets(ctx context.Context, writes []ForwardWrite) ([]ForwardOption, map[string]int, error) {
	if len(writes) == 0 {
		return nil, nil, ErrInvalid
	}
	hops, err := s.forwardHops(ctx, s.pool, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	proposed := make(map[string]int, len(writes))
	next := writes[len(writes)-1].Input.ForwardTarget
	for i := len(writes) - 1; i >= 0; i-- {
		item := writes[i]
		input := item.Input
		id := "preview:" + item.Config.AgentID
		proposed[id] = 0
		target := serverconfig.ForwardTarget{
			ConfigID: id, AgentID: item.Config.AgentID, Engine: item.Config.Engine, InstanceID: item.InstanceID,
			Tag: input.Tag, Port: input.Port, Protocol: input.Protocol,
		}
		address, _ := serverconfig.NormalizeClientAddress(item.Address)
		hops = append(hops, forwardHop{
			listen: input.Listen, option: ForwardOption{Target: target, Address: address, Port: input.Port, Network: input.Network},
			next: next, nextAddress: input.TargetAddress, nextPort: input.TargetPort,
		})
		next = &target
	}
	g, err := newForwardGraph(ctx, hops)
	if err != nil {
		return nil, nil, err
	}
	versions, err := g.dependencies(ctx, proposed)
	if err != nil {
		return nil, nil, err
	}
	for id := range proposed {
		delete(versions, id)
	}
	refs := []ForwardOption{}
	for target := writes[len(writes)-1].Input.ForwardTarget; target != nil; {
		hop, ok := g.byTarget[*target]
		if !ok || hop.version == 0 {
			return nil, nil, errForwardStale
		}
		refs = append(refs, hop.option)
		target = hop.next
	}
	return refs, versions, nil
}

// The entire chain is checked and locked together before creating its tasks.
// This key is private to the transaction and covers exact revisions only.
type validatedForwardKey struct{}

func (s *Store) validateForwardDeployment(ctx context.Context, tx pgx.Tx, task core.Task, owner string) error {
	if validated, ok := ctx.Value(validatedForwardKey{}).(map[string]int); ok && validated[task.ConfigID] == task.ConfigVersion {
		return nil
	}
	if !hasForwardListener(task) {
		return nil
	}
	scope := scopeForConfig(ctx)
	ctx = WithConfigScope(ctx, owner, owner == "" || scope.Admin && scope.OwnerID == owner)
	return s.validateForwardSources(ctx, tx, map[string]int{task.ConfigID: task.ConfigVersion}, nil, nil)
}

func hasForwardListener(task core.Task) bool {
	return slices.ContainsFunc(serverconfig.ParseAll(task.Engine, task.ConfigContent), func(in serverconfig.Input) bool { return in.Protocol == serverconfig.ProtocolPortForward })
}

// A selected listener may have disappeared while a deployment was queued.
// Re-evaluate the graph as its owner, never as the connecting Agent. Do not
// repeat this on reconnect: a running task may already have applied its snapshot.
func (s *Store) checkQueuedForwardTargets(ctx context.Context, tx pgx.Tx, task core.Task) error {
	if !hasForwardListener(task) {
		return nil
	}
	var owner string
	var admin bool
	err := tx.QueryRow(ctx, `SELECT c.owner_id, c.owner_id='' OR EXISTS (
 SELECT 1 FROM panel_users u WHERE u.id=c.owner_id AND u.role='admin' AND NOT u.disabled)
 FROM configs c WHERE c.id=$1 AND c.agent_id IS NOT NULL`, task.ConfigID).Scan(&owner, &admin)
	if errors.Is(err, pgx.ErrNoRows) {
		// An unbound configuration has no workspace listener identities.
		return nil
	}
	if err != nil {
		return err
	}
	ctx = WithConfigScope(ctx, owner, admin)
	_, _, err = s.forwardDependencies(ctx, tx, map[string]int{task.ConfigID: task.ConfigVersion}, nil)
	return err
}

func (s *Store) forwardDependencies(ctx context.Context, tx pgx.Tx, sources map[string]int, edit *forwardSelection) (forwardGraph, map[string]int, error) {
	hops, err := s.forwardHops(ctx, tx, nil, edit)
	if err != nil {
		return forwardGraph{}, nil, err
	}
	graph, err := newForwardGraph(ctx, hops)
	if err != nil {
		return forwardGraph{}, nil, err
	}
	versions, err := graph.dependencies(ctx, sources)
	return graph, versions, err
}

func (s *Store) validateForwardSources(ctx context.Context, tx pgx.Tx, sources, references map[string]int, edit *forwardSelection) error {
	graph, versions, err := s.forwardDependencies(ctx, tx, sources, edit)
	if err != nil {
		return err
	}
	for id, version := range references {
		if versions[id] != version {
			return errForwardStale
		}
	}
	ids := make([]string, 0, len(versions))
	for id := range versions {
		ids = append(ids, id)
	}
	// The source is already locked. Never wait for another editing source
	// in reverse order. Address/instance preferences serialize on the Agent;
	// live metrics are independent and need their own lock as well.
	rows, err := tx.Query(ctx, `SELECT c.id,c.version FROM configs c JOIN agents a ON a.id=c.agent_id
		WHERE c.id=ANY($1) AND c.deleted_at IS NULL AND a.revoked_at IS NULL
		ORDER BY a.id,c.id FOR SHARE OF c,a SKIP LOCKED`, ids)
	if err != nil {
		return err
	}
	matched := 0
	for rows.Next() {
		var id string
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			rows.Close()
			return err
		}
		if versions[id] == version {
			matched++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if matched != len(ids) {
		return errForwardStale
	}
	if _, err = tx.Exec(ctx, `SELECT agent_id FROM agent_live_state WHERE agent_id IN (SELECT agent_id FROM configs WHERE id=ANY($1)) FOR SHARE NOWAIT`, ids); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return errForwardStale
		}
		return err
	}
	// Re-resolve only locked dependencies, including preferences and live
	// addresses which can change without creating a new configuration.
	fresh, err := s.forwardHops(ctx, tx, ids, edit)
	if err != nil {
		return err
	}
	refreshed := make(map[serverconfig.ForwardTarget]ForwardOption, len(fresh))
	for _, hop := range fresh {
		refreshed[hop.option.Target] = hop.option
	}
	for target, hop := range graph.byTarget {
		if _, used := versions[target.ConfigID]; used && refreshed[target] != hop.option {
			return errForwardStale
		}
	}
	return nil
}
