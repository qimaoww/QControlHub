package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/certificates"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
	"golang.org/x/crypto/acme"
)

type certificateChallengeState struct {
	TargetName    string                    `json:"target_name,omitempty"`
	Zone          certificates.DNSZone      `json:"zone,omitempty"`
	Borrowed      bool                      `json:"borrowed,omitempty"`
	BeforeIDs     []string                  `json:"before_ids,omitempty"`
	CreatePending bool                      `json:"create_pending,omitempty"`
	CreateStarted *time.Time                `json:"create_started,omitempty"`
	Public        core.CertificateChallenge `json:"public"`
	URL           string                    `json:"url"`
	AuthURL       string                    `json:"auth_url,omitempty"`
	Record        certificates.DNSRecord    `json:"record"`
}
type certificateOrderState struct {
	URL          string                      `json:"url"`
	Key          string                      `json:"key"`
	CSR          []byte                      `json:"csr"`
	Challenges   []certificateChallengeState `json:"challenges"`
	Cleanup      bool                        `json:"cleanup"`
	FailureStage string                      `json:"failure_stage,omitempty"`
	CleanupError string                      `json:"cleanup_error,omitempty"`
}

var errCertificateOrderInvalid = errors.New("ACME 订单已失效")

func (s *Store) CreateACMECertificate(ctx context.Context, item core.Certificate) (core.Certificate, error) {
	if item.Method != "dns-api" && item.Method != "dns-manual" && item.Method != "http-01" {
		return item, ErrInvalid
	}
	if item.AutoRenew && item.Method == "dns-manual" {
		return item, fmt.Errorf("%w: 手动 DNS 续期需要人工配合", ErrInvalid)
	}
	if _, _, err := certificates.NewKey(item.KeyType); err != nil {
		return item, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var account certificates.ACMEAccount
	meta, err := s.CertificateAccountSecret(ctx, item.AccountID, "acme", &account)
	if err != nil {
		return item, err
	}
	item.CA = meta.CA
	item.Source = "acme"
	item.Status = "queued"
	if item.Method == "dns-api" {
		var credentials certificates.DNSCredentials
		if _, err = s.CertificateAccountSecret(ctx, item.DNSAccountID, "dns", &credentials); err != nil {
			return item, err
		}
	} else {
		item.DNSAccountID = ""
	}
	names, err := certificates.Domains(item.Domains)
	if err != nil {
		return item, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	item.Domains = names
	if item.Method == "http-01" {
		for _, name := range names {
			if strings.HasPrefix(name, "*.") {
				return item, fmt.Errorf("%w: HTTP-01 不支持泛域名，请选择 DNS-01", ErrInvalid)
			}
			if err = s.CheckCertificateHTTPPermission(ctx, item.AgentID, name); err != nil {
				return item, err
			}
		}
	} else {
		item.AgentID = ""
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return item, err
	}
	defer tx.Rollback(ctx)
	if err = s.createCertificateTx(ctx, tx, &item); err != nil {
		return item, err
	}
	if err = recordAPIKeyWork(ctx, tx, "certificate-auto-renew", item.ID); err != nil {
		return item, err
	}
	if err = s.queueCertificateOrderTx(ctx, tx, item); err != nil {
		return item, err
	}
	return item, tx.Commit(ctx)
}
func (s *Store) queueCertificateOrderTx(ctx context.Context, tx pgx.Tx, item core.Certificate) error {
	sealed, err := s.sealCertificate(certificateOrderState{})
	if err != nil {
		return err
	}
	id, err := core.NewID("cor")
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO certificate_orders(id,certificate_id,owner_id,status,secret) VALUES($1,$2,$3,'queued',$4)`, id, item.ID, item.OwnerID, sealed)
	if err != nil {
		return mapError(err)
	}
	return recordAPIKeyWork(ctx, tx, "certificate-order", id)
}
func (s *Store) RenewCertificate(ctx context.Context, id string) error {
	item, err := s.GetCertificate(ctx, id)
	if err != nil {
		return err
	}
	if !item.Owned {
		return ErrForbidden
	}
	if item.Method == "http-01" {
		for _, domain := range item.Domains {
			if err = s.CheckCertificateHTTPPermission(ctx, item.AgentID, domain); err != nil {
				return err
			}
		}
	}
	if item.Source != "acme" {
		return fmt.Errorf("%w: 导入与自签证书请使用替换入口", ErrInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockAgentUser(ctx, tx); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT id FROM panel_certificates WHERE id=$1 FOR UPDATE`, id); err != nil {
		return err
	}
	if err = s.queueCertificateOrderTx(ctx, tx, item); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (s *Store) CertificateOrders(ctx context.Context, id string) ([]core.CertificateOrder, error) {
	item, err := s.GetCertificate(ctx, id)
	if err != nil {
		return nil, err
	}
	if !item.Owned {
		return []core.CertificateOrder{}, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id,status,stage,error,attempt,created_at,updated_at,next_attempt,secret FROM certificate_orders WHERE certificate_id=$1 AND owner_id=$2 ORDER BY created_at DESC LIMIT 50`, id, certificateActor(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.CertificateOrder{}
	for rows.Next() {
		order := core.CertificateOrder{CertificateID: id}
		var secret string
		if err := rows.Scan(&order.ID, &order.Status, &order.Stage, &order.Error, &order.Attempt, &order.CreatedAt, &order.UpdatedAt, &order.NextAttempt, &secret); err != nil {
			return nil, err
		}
		var state certificateOrderState
		if err = s.openCertificate(secret, &state); err != nil {
			return nil, err
		}
		order.Challenges = []core.CertificateChallenge{}
		order.FailureStage = state.FailureStage
		order.CleanupError = state.CleanupError
		if order.Status == "waiting_dns" || (order.Stage != "cleanup" && (order.Status == "succeeded" || order.Status == "failed" || order.Status == "canceled")) {
			order.NextAttempt = nil
		}
		for _, challenge := range state.Challenges {
			order.Challenges = append(order.Challenges, challenge.Public)
		}
		out = append(out, order)
	}
	return out, rows.Err()
}
func (s *Store) ContinueCertificateOrder(ctx context.Context, id, orderID string, cancel bool) error {
	item, err := s.GetCertificate(ctx, id)
	if err != nil {
		return err
	}
	if !item.Owned {
		return ErrForbidden
	}
	status := "queued"
	valid := []string{"waiting_dns"}
	if cancel {
		status = "canceling"
		valid = []string{"queued", "running", "waiting_dns", "validating", "failed"}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE certificate_orders SET status=$4,stage=CASE WHEN $4='canceling' THEN 'cleanup' ELSE 'continuing' END,error='',next_attempt=now(),updated_at=now() WHERE id=$1 AND certificate_id=$2 AND owner_id=$3 AND status=ANY($5::text[])`, orderID, id, certificateActor(ctx), status, valid)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	if err = recordAPIKeyWork(ctx, tx, "certificate-order", orderID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if cancel && item.AgentID != "" {
		s.signalChallengeReadyAfterCommit(ctx, item.AgentID)
	}
	return nil
}
func (s *Store) CheckCertificateHTTPPermission(ctx context.Context, agentID, domain string) error {
	names, err := certificates.Domains([]string{domain})
	if err != nil || strings.HasPrefix(names[0], "*.") {
		return fmt.Errorf("%w: HTTP-01 不支持此域名，请使用 DNS-01", ErrInvalid)
	}
	nodes, err := s.CertificateHTTPNodes(ctx)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if n.ID != agentID {
			continue
		}
		if !n.Owned && !slices.Contains(n.Domains, names[0]) {
			return fmt.Errorf("%w: 域名 %s 不在节点授权范围内", ErrForbidden, names[0])
		}
		if !n.Available {
			if n.TemporaryUnavailable {
				return fmt.Errorf("%w: %s", ErrConflict, n.Reason)
			}
			return fmt.Errorf("%w: %s", ErrForbidden, n.Reason)
		}
		return nil
	}
	return fmt.Errorf("%w: 无节点 HTTP-01 认证权限", ErrForbidden)
}
func (s *Store) SetCertificateHTTPGrant(ctx context.Context, grant core.HTTPChallengeGrant, remove bool) error {
	names, err := certificates.Domains([]string{grant.Domain})
	if err != nil || strings.HasPrefix(names[0], "*.") {
		return ErrInvalid
	}
	grant.Domain = names[0]
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockAgentUser(ctx, tx); err != nil {
		return err
	}
	var owner string
	if err = tx.QueryRow(ctx, `SELECT owner_id FROM agents WHERE id=$1 AND owner_id=$2 AND revoked_at IS NULL FOR UPDATE`, grant.AgentID, certificateActor(ctx)).Scan(&owner); err != nil {
		return mapError(err)
	}
	if grant.Username != "" {
		if err = tx.QueryRow(ctx, `SELECT u.id FROM panel_users u JOIN agent_shares sh ON sh.user_id=u.id WHERE u.username=$1 AND sh.agent_id=$2 AND sh.status='accepted'`, grant.Username, grant.AgentID).Scan(&grant.UserID); err != nil {
			return mapError(err)
		}
	}
	var otherOwner bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM certificate_http_grants WHERE agent_id=$1 AND domain=$2 AND user_id<>$3)`, grant.AgentID, grant.Domain, grant.UserID).Scan(&otherOwner); err != nil {
		return err
	}
	if otherOwner {
		return fmt.Errorf("%w: 此域名入口已分配给另一用户", ErrConflict)
	}
	if remove {
		_, err = tx.Exec(ctx, `DELETE FROM certificate_http_grants WHERE agent_id=$1 AND domain=$2 AND user_id=$3`, grant.AgentID, grant.Domain, grant.UserID)
	} else {
		var allowed bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_shares s JOIN panel_users u ON u.id=s.user_id WHERE s.agent_id=$1 AND s.user_id=$2 AND s.enabled AND s.status='accepted' AND NOT u.disabled)`, grant.AgentID, grant.UserID).Scan(&allowed)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		_, err = tx.Exec(ctx, `INSERT INTO certificate_http_grants(agent_id,domain,user_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, grant.AgentID, grant.Domain, grant.UserID)
	}
	if err != nil {
		return mapError(err)
	}
	if remove {
		if _, err = tx.Exec(ctx, `DELETE FROM certificate_http_challenges h USING certificate_orders o WHERE h.order_id=o.id AND h.agent_id=$1 AND h.domain=$2 AND o.owner_id=$3`, grant.AgentID, grant.Domain, grant.UserID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE agents SET sharing_revision=sharing_revision+1 WHERE id=$1`, grant.AgentID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE panel_users SET agent_access_revision=agent_access_revision+1 WHERE id=$1`, grant.UserID); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if remove {
		s.signalChallengeReadyAfterCommit(ctx, grant.AgentID)
	}
	return nil
}
func (s *Store) CertificateHTTPGrants(ctx context.Context) ([]core.HTTPChallengeGrant, error) {
	rows, err := s.pool.Query(ctx, `SELECT g.agent_id,g.user_id,g.domain,u.username FROM certificate_http_grants g JOIN agents a ON a.id=g.agent_id JOIN panel_users u ON u.id=g.user_id WHERE a.owner_id=$1 OR g.user_id=$1`, certificateActor(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.HTTPChallengeGrant{}
	for rows.Next() {
		var g core.HTTPChallengeGrant
		if err = rows.Scan(&g.AgentID, &g.UserID, &g.Domain, &g.Username); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Only the signed Agent websocket can read this public challenge payload.
func (s *Store) AgentCertificateChallenges(ctx context.Context, id string) ([]core.HTTPChallenge, error) {
	rows, err := s.pool.Query(ctx, `SELECT h.order_id,h.domain,h.token,h.value,h.expires_at FROM certificate_http_challenges h JOIN certificate_orders o ON o.id=h.order_id JOIN agents a ON a.id=h.agent_id WHERE h.agent_id=$1 AND h.expires_at>now() AND o.status IN ('queued','running','validating') AND NOT EXISTS(SELECT 1 FROM panel_users u WHERE u.id=o.owner_id AND u.disabled) AND (a.owner_id=o.owner_id OR EXISTS(SELECT 1 FROM certificate_http_grants g JOIN agent_shares sh ON sh.agent_id=g.agent_id AND sh.user_id=g.user_id WHERE g.agent_id=a.id AND g.domain=h.domain AND g.user_id=o.owner_id AND sh.enabled AND sh.status='accepted'))`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.HTTPChallenge{}
	for rows.Next() {
		var h core.HTTPChallenge
		if err = rows.Scan(&h.OrderID, &h.Domain, &h.Token, &h.Value, &h.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
func (s *Store) saveCertificateOrderState(ctx context.Context, id string, state certificateOrderState, stage string) error {
	sealed, err := s.sealCertificate(state)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE certificate_orders SET secret=$2,stage=$3,updated_at=now() WHERE id=$1 AND status NOT IN ('canceling','canceled','succeeded')`, id, sealed, stage)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("订单已取消或结束")
	}
	return nil
}
func (s *Store) certificateOrderCanceled(ctx context.Context, id string) bool {
	if allowed, err := apiKeyWorkAllowed(ctx, s.pool, "certificate-order", id); err != nil {
		return true
	} else if !allowed {
		_, _ = s.pool.Exec(ctx, `UPDATE certificate_orders SET status='canceling',stage='cleanup',error='API Key 授权已失效',updated_at=now() WHERE id=$1 AND status NOT IN ('succeeded','failed','canceled')`, id)
		return true
	}

	var status string
	return s.pool.QueryRow(ctx, `SELECT status FROM certificate_orders WHERE id=$1`, id).Scan(&status) != nil || status == "canceling" || status == "canceled"
}
func (s *Store) cleanupCertificateOrder(ctx context.Context, item core.Certificate, id string, state *certificateOrderState) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM certificate_http_challenges WHERE order_id=$1`, id); err != nil {
		return err
	}
	if item.AgentID != "" {
		s.signalChallengeReady(item.AgentID)
	}
	needsDNS := false
	for _, c := range state.Challenges {
		needsDNS = needsDNS || c.CreatePending || (c.Record.ID != "" && !c.Borrowed)
	}
	if item.Method == "dns-api" && needsDNS {
		var credentials certificates.DNSCredentials
		account, err := s.CertificateAccountSecret(ctx, item.DNSAccountID, "dns", &credentials)
		if err != nil {
			return err
		}
		client := certificates.DNSClient{Provider: account.Provider, Credentials: credentials, HTTP: s.certificateDNSHTTP}
		for i := range state.Challenges {
			if state.Challenges[i].CreatePending && state.Challenges[i].Record.ID == "" {
				if err = s.recoverDNSCreate(ctx, client, &state.Challenges[i]); err != nil {
					return err
				}
			}
			r := state.Challenges[i].Record
			if r.ID != "" && !state.Challenges[i].Borrowed {
				// A prior cleanup may have deleted the record just before a
				// crash. Exact lookup makes retry safe without touching peers.
				found, findErr := client.Matches(ctx, r, state.Challenges[i].dnsName(), state.Challenges[i].Public.Value)
				if findErr != nil {
					return findErr
				}
				if found {
					if err = client.Delete(ctx, r); err != nil {
						return err
					}
				}
				state.Challenges[i].Record = certificates.DNSRecord{}
				sealed, sealErr := s.sealCertificate(state)
				if sealErr != nil {
					return sealErr
				}
				if _, err = s.pool.Exec(ctx, `UPDATE certificate_orders SET secret=$2 WHERE id=$1`, id, sealed); err != nil {
					return err
				}
			}
		}
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM certificate_dns_leases WHERE order_id=$1`, id); err != nil {
		return err
	}
	state.Cleanup = true
	sealed, err := s.sealCertificate(state)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE certificate_orders SET secret=$2 WHERE id=$1`, id, sealed)
	return err
}

// HTTP preflight checks every address without proxying or following redirects.
// The caller checks node/domain authority before any public network operation.
func checkHTTPChallenge(ctx context.Context, domain, token, value string) error {
	return checkHTTPChallengeWith(ctx, domain, token, value, net.DefaultResolver.LookupIPAddr, (&net.Dialer{Timeout: 5 * time.Second}).DialContext)
}

// Challenge snapshots arrive on the Agent's authenticated polling channel. Keep
// this order's routes alive while the first snapshot and listener become ready.
func waitHTTPChallenge(ctx context.Context, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := check(ctx)
		if err == nil || errors.Is(err, ErrForbidden) || errors.Is(err, context.Canceled) {
			return err
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%v: %w", err, ctx.Err())
		case <-timer.C:
		}
	}
}

func checkHTTPChallengeWith(ctx context.Context, domain, token, value string, lookup func(context.Context, string) ([]net.IPAddr, error), dial func(context.Context, string, string) (net.Conn, error)) error {
	addresses, err := lookup(ctx, domain)
	if err != nil || len(addresses) == 0 {
		return errors.New("A/AAAA 解析失败")
	}
	if len(addresses) > 32 {
		return errors.New("域名地址数量过多")
	}
	for _, address := range addresses {
		if !netpolicy.IsPublicAddress(netip.MustParseAddr(address.IP.String())) {
			return errors.New("HTTP-01 必须使用公网 A/AAAA 地址")
		}
		ip := address.IP.String()
		transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dial(ctx, "tcp", net.JoinHostPort(ip, "80"))
		}}
		client := &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+domain+"/.well-known/acme-challenge/"+token, nil)
		resp, err := client.Do(req)
		if err != nil {
			transport.CloseIdleConnections()
			return fmt.Errorf("%s:80 无法访问；检查防火墙、IPv4/IPv6 与挑战路由", ip)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		transport.CloseIdleConnections()
		if resp.StatusCode != 200 || string(body) != value {
			return fmt.Errorf("%s:80 挑战路径不匹配；请将现有站点的 ACME 路由转发至节点 127.0.0.1:9080，并保留 Host", ip)
		}
	}
	return nil
}
func (s *Store) processCertificateOrder(ctx context.Context, item core.Certificate, id, status string, state certificateOrderState) error {
	if status == "canceling" {
		return s.finishCertificateOrderCleanup(ctx, item, id, &state)
	}
	if s.certificateOrderCanceled(ctx, id) {
		return ErrForbidden
	}
	if err := certificateUserActive(ctx, s.pool, item.OwnerID); err != nil {
		return err
	}
	if item.Method == "http-01" {
		for _, domain := range item.Domains {
			if err := s.CheckCertificateHTTPPermission(ctx, item.AgentID, domain); err != nil {
				return err
			}
		}
	}
	var account certificates.ACMEAccount
	accountMeta, err := s.CertificateAccountSecret(ctx, item.AccountID, "acme", &account)
	if err != nil {
		return fmt.Errorf("读取 ACME 申请账号失败：%w", err)
	}
	client, err := certificates.Client(accountMeta.CA, account)
	if err != nil {
		return err
	}
	var order *acme.Order
	if state.URL == "" {
		order, err = client.AuthorizeOrder(ctx, acme.DomainIDs(item.Domains...))
		if err != nil {
			return errors.New("ACME 创建订单失败，请检查域名、账号和 CA 限额")
		}
		state.URL = order.URI
		state.CSR, state.Key, err = certificates.CSR(item.Domains, item.KeyType)
		if err != nil {
			return err
		}
		if err = s.saveCertificateOrderState(ctx, id, state, "order_created"); err != nil {
			return err
		}
	} else {
		order, err = client.GetOrder(ctx, state.URL)
		if err != nil {
			return errors.New("ACME 订单读取失败")
		}
	}
	if order.Status == acme.StatusInvalid {
		return fmt.Errorf("%w，请重新申请", errCertificateOrderInvalid)
	}
	if order.Status == acme.StatusPending && len(state.Challenges) == 0 {
		for _, authURL := range order.AuthzURLs {
			auth, err := client.GetAuthorization(ctx, authURL)
			if err != nil {
				return errors.New("ACME 授权读取失败")
			}
			domain := auth.Identifier.Value
			if auth.Wildcard {
				domain = "*." + strings.TrimPrefix(domain, "*.")
			}
			switch auth.Status {
			case acme.StatusInvalid, acme.StatusExpired, acme.StatusDeactivated, acme.StatusRevoked:
				return fmt.Errorf("%w: 域名 %s 授权失效，请重新申请", errCertificateOrderInvalid, domain)
			}
			typ := "dns-01"
			if item.Method == "http-01" {
				typ = "http-01"
			}
			if auth.Status == acme.StatusValid {
				state.Challenges = append(state.Challenges, certificateChallengeState{AuthURL: authURL, Public: core.CertificateChallenge{Domain: domain, Type: typ, Status: auth.Status}})
				continue
			}
			var challenge *acme.Challenge
			for _, c := range auth.Challenges {
				if c.Type == typ {
					challenge = c
					break
				}
			}
			if challenge == nil {
				return errors.New("CA 不支持所选验证方式")
			}
			name := "_acme-challenge." + strings.TrimPrefix(auth.Identifier.Value, "*.")
			var value string
			if typ == "dns-01" {
				value, err = client.DNS01ChallengeRecord(challenge.Token)
			} else {
				value, err = client.HTTP01ChallengeResponse(challenge.Token)
			}
			if err != nil {
				return err
			}
			state.Challenges = append(state.Challenges, certificateChallengeState{Public: core.CertificateChallenge{Domain: domain, Token: challenge.Token, Value: value, Name: name, Type: typ, Status: auth.Status}, URL: challenge.URI, AuthURL: authURL})
		}
		if err = s.saveCertificateOrderState(ctx, id, state, "challenges_ready"); err != nil {
			return err
		}
	}
	// Refresh authorizations before touching providers. A CA may already have
	// validated one SAN while another still waits for propagation after restart.
	if order.Status == acme.StatusPending {
		for i := range state.Challenges {
			c := &state.Challenges[i]
			if c.AuthURL != "" {
				auth, authErr := client.GetAuthorization(ctx, c.AuthURL)
				if authErr != nil {
					return errors.New("ACME 域名授权状态读取失败")
				}
				c.Public.Status = auth.Status
				for _, challenge := range auth.Challenges {
					if challenge.URI == c.URL && challenge.Status == acme.StatusProcessing {
						c.Public.Status = acme.StatusProcessing
					}
				}
				switch auth.Status {
				case acme.StatusInvalid, acme.StatusExpired, acme.StatusDeactivated, acme.StatusRevoked:
					return fmt.Errorf("%w: 域名 %s 验证失败；请检查 DNS 或公网挑战入口后重新申请", errCertificateOrderInvalid, c.Public.Domain)
				}
			}
		}
	}
	pending := false
	for _, challenge := range state.Challenges {
		pending = pending || challenge.Public.Status != acme.StatusValid
	}
	// Newly prepared records wait for consent. Once continued, the durable
	// stage lets a restarted running worker resume validation without asking
	// the user to submit the same consent again.
	if order.Status == acme.StatusPending && item.Method == "dns-manual" && pending {
		var stage string
		if err = s.pool.QueryRow(ctx, `SELECT stage FROM certificate_orders WHERE id=$1`, id).Scan(&stage); err != nil {
			return err
		}
		if stage == "challenges_ready" {
			_, err = s.pool.Exec(ctx, `UPDATE certificate_orders SET status='waiting_dns',stage='waiting_dns',updated_at=now() WHERE id=$1 AND status<>'canceling'`, id)
			return err
		}
	}
	if order.Status == acme.StatusPending && item.Method == "dns-api" {
		var credentials certificates.DNSCredentials
		meta, err := s.CertificateAccountSecret(ctx, item.DNSAccountID, "dns", &credentials)
		if err != nil {
			return fmt.Errorf("读取 DNS 账号失败：%w", err)
		}
		dns := certificates.DNSClient{Provider: meta.Provider, Credentials: credentials, HTTP: s.certificateDNSHTTP}
		for i := range state.Challenges {
			c := &state.Challenges[i]
			if c.Public.Status == acme.StatusValid {
				continue
			}
			if s.certificateOrderCanceled(ctx, id) {
				return errors.New("订单已取消")
			}
			if c.Record.ID == "" && c.CreatePending {
				if err = s.recoverDNSCreate(ctx, dns, c); err != nil {
					return err
				}
			}
			if c.Record.ID != "" {
				// A restart/retry can retain a receipt after the TXT record has
				// disappeared. Recreate only after an exact successful lookup;
				// lookup failures must never trigger another provider write.
				found, findErr := dns.Matches(ctx, c.Record, c.dnsName(), c.Public.Value)
				if findErr != nil {
					return findErr
				}
				if !found {
					c.Record = certificates.DNSRecord{}
					c.Borrowed = false
				}
			}
			if c.Record.ID == "" {
				if c.Zone.Name == "" {
					c.TargetName, c.Zone, err = dns.Target(ctx, s.certificateTXTResolver(), c.Public.Name)
					if err != nil {
						return err
					}
				}
				tag, leaseErr := s.pool.Exec(ctx, `INSERT INTO certificate_dns_leases(name,value,order_id) VALUES($1,$2,$3) ON CONFLICT(name,value) DO UPDATE SET order_id=EXCLUDED.order_id WHERE certificate_dns_leases.order_id=EXCLUDED.order_id`, c.dnsName(), c.Public.Value, id)
				if leaseErr != nil {
					return leaseErr
				}
				if tag.RowsAffected() == 0 {
					return errors.New("同名 DNS 挑战正在由其他订单处理，稍后重试")
				}
				previous, findErr := dns.FindInZone(ctx, c.Zone.ID, c.dnsName(), c.Public.Value)
				if findErr != nil {
					return findErr
				}
				if len(previous) > 0 {
					// This value already satisfies validation, but belongs to
					// someone else. Reuse it without claiming cleanup ownership.
					c.Record, c.Borrowed = previous[0], true
					if err = s.saveCertificateOrderState(ctx, id, state, "dns_created"); err != nil {
						return err
					}
					continue
				}
				c.BeforeIDs = nil
				c.CreatePending = true
				started := time.Now().UTC()
				c.CreateStarted = &started
				if err = s.saveCertificateOrderState(ctx, id, state, "dns_create_intent"); err != nil {
					return err
				}
				c.Record, err = dns.CreateInZone(ctx, c.Zone, c.dnsName(), c.Public.Value)
				if err != nil {
					return err
				}
				c.CreatePending = false
				c.CreateStarted = nil
				if err = s.saveCertificateOrderState(ctx, id, state, "dns_created"); err != nil {
					cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
					defer done()
					_ = dns.Delete(cleanup, c.Record)
					return err
				}
			}
		}
	}
	if order.Status == acme.StatusPending && item.Method == "http-01" {
		for _, challenge := range state.Challenges {
			if challenge.Public.Status == acme.StatusValid {
				continue
			}
			if err = s.CheckCertificateHTTPPermission(ctx, item.AgentID, challenge.Public.Domain); err != nil {
				return err
			}
			_, err = s.pool.Exec(ctx, `INSERT INTO certificate_http_challenges(order_id,agent_id,domain,token,value,expires_at) VALUES($1,$2,$3,$4,$5,now()+interval '15 minutes') ON CONFLICT(order_id,domain,token) DO UPDATE SET expires_at=EXCLUDED.expires_at`, id, item.AgentID, challenge.Public.Domain, challenge.Public.Token, challenge.Public.Value)
			if err != nil {
				return err
			}
		}
		if item.Method == "http-01" && item.AgentID != "" {
			s.signalChallengeReady(item.AgentID)
		}
		if err = s.saveCertificateOrderState(ctx, id, state, "http_preflight"); err != nil {
			return err
		}
	}
	if order.Status == acme.StatusPending {
		for i := range state.Challenges {
			c := &state.Challenges[i]

			if c.Public.Status == acme.StatusValid || c.Public.Status == acme.StatusProcessing {
				continue
			}
			if s.certificateOrderCanceled(ctx, id) {
				return errors.New("订单已取消")
			}
			if item.Method == "http-01" {
				if err = waitHTTPChallenge(ctx, func(probeCtx context.Context) error {
					if s.certificateOrderCanceled(probeCtx, id) {
						return context.Canceled
					}
					if err := s.CheckCertificateHTTPPermission(probeCtx, item.AgentID, c.Public.Domain); err != nil {
						return err
					}
					return checkHTTPChallenge(probeCtx, c.Public.Domain, c.Public.Token, c.Public.Value)
				}); err != nil {
					return fmt.Errorf("域名 %s: %w", c.Public.Domain, err)
				}
			} else {
				values, lookupErr := s.certificateTXTResolver().LookupTXT(ctx, c.Public.Name)
				found := false
				for _, v := range values {
					found = found || v == c.Public.Value
				}
				if lookupErr != nil || !found {
					return fmt.Errorf("DNS TXT 尚未传播: %s；请保留已有记录，等待后继续", c.Public.Name)
				}
			}
			if _, err = client.Accept(ctx, &acme.Challenge{URI: c.URL}); err != nil {
				return errors.New("CA 拒绝挑战；检查验证入口后重新申请")
			}
			c.Public.Status = "processing"
			if err = s.saveCertificateOrderState(ctx, id, state, "validating"); err != nil {
				return err
			}
		}
	}
	order, err = client.WaitOrder(ctx, state.URL)
	if err != nil {
		var orderError *acme.OrderError
		if errors.As(err, &orderError) && orderError.Status == acme.StatusInvalid {
			return fmt.Errorf("%w，请检查所有域名入口后重新申请", errCertificateOrderInvalid)
		}
		return errors.New("CA 验证尚未完成或失败，请检查所有域名入口")
	}
	for i := range state.Challenges {
		state.Challenges[i].Public.Status = acme.StatusValid
	}
	if err = s.saveCertificateOrderState(ctx, id, state, "finalizing"); err != nil {
		return err
	}
	if s.certificateOrderCanceled(ctx, id) {
		return errors.New("订单已取消")
	}
	if item.Method == "http-01" {
		for _, domain := range item.Domains {
			if err = s.CheckCertificateHTTPPermission(ctx, item.AgentID, domain); err != nil {
				return err
			}
		}
	}
	var pair certificates.Pair
	if order.Status == acme.StatusValid && order.CertURL != "" {
		chain, err := client.FetchCert(ctx, order.CertURL, true)
		if err != nil {
			return errors.New("CA 证书下载失败")
		}
		pair = certificatePairFromDER(chain, state.Key)
	} else if order.Status == acme.StatusReady {
		order.URI = state.URL
		pair, err = certificates.Finalize(ctx, client, order, state.CSR, state.Key)
		if err != nil {
			return err
		}
	} else {
		return errors.New("CA 尚未返回证书下载地址，将按原订单重试")
	}
	if err = certificates.Covers(pair, item.Domains); err != nil {
		return err
	}
	info, err := certificates.Inspect(pair, time.Now())
	if err != nil {
		return err
	}
	sealed, err := s.sealCertificate(pair)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var currentStatus string
	if err = tx.QueryRow(ctx, `SELECT status FROM certificate_orders WHERE id=$1 FOR UPDATE`, id).Scan(&currentStatus); err != nil {
		return err
	}
	if currentStatus == "canceling" {
		return errors.New("订单已取消")
	}
	if err = certificateUserActive(ctx, tx, item.OwnerID); err != nil {
		return err
	}
	if err = lockAPIKeyWork(ctx, tx, "certificate-order", id); err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, `UPDATE panel_certificates SET version=version+1 WHERE id=$1 RETURNING version`, item.ID).Scan(&item.Version); err != nil {
		return err
	}
	item.NotBefore = &info.NotBefore
	item.NotAfter = &info.NotAfter
	item.Fingerprint = info.Fingerprint
	item.KeyType = info.KeyType
	item.Status = "issued"
	item.Error = ""
	raw, _ := json.Marshal(item)
	if _, err = tx.Exec(ctx, `INSERT INTO certificate_versions(certificate_id,version,secret,metadata) VALUES($1,$2,$3,$4)`, item.ID, item.Version, sealed, raw); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE panel_certificates SET metadata=$2,next_attempt=now()+interval '1 day' WHERE id=$1`, item.ID, raw); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE certificate_orders SET status='succeeded',stage='cleanup',updated_at=now(),error='' WHERE id=$1`, id); err != nil {
		return err
	}
	if err = recordAPIKeyWork(ctx, tx, "certificate-version", item.ID); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return s.finishCertificateOrderCleanup(ctx, item, id, &state)
}

// Issuance and cleanup have independent outcomes. Keep failed issuance details
// while retrying cleanup; never report a successful issuance as failed.
func (s *Store) finishCertificateOrderCleanup(ctx context.Context, item core.Certificate, id string, state *certificateOrderState) error {
	cleanupErr := s.cleanupCertificateOrder(ctx, item, id, state)
	// The provider may use the entire execution deadline. Persist its result
	// with a separate bounded context so a timeout still schedules cleanup.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	state.CleanupError = ""
	if cleanupErr != nil {
		state.CleanupError = truncate(core.DiagnosticText(cleanupErr.Error()), 1000)
	}
	sealed, err := s.sealCertificate(state)
	if err != nil {
		return err
	}
	if cleanupErr != nil {
		_, updateErr := s.pool.Exec(persistCtx, `UPDATE certificate_orders SET secret=$2,next_attempt=now()+interval '5 minutes',updated_at=now() WHERE id=$1`, id, sealed)
		if updateErr == nil {
			updateErr = s.retainBackgroundFailure(persistCtx, item.OwnerID, "证书清理", id, "cleanup", cleanupErr)
		}
		return updateErr
	}
	_, err = s.pool.Exec(persistCtx, `UPDATE certificate_orders SET secret=$2,status=CASE WHEN status='canceling' THEN 'canceled' ELSE status END,stage='complete',error=CASE WHEN status='failed' THEN error ELSE '' END,updated_at=now() WHERE id=$1`, id, sealed)
	return err
}

func (s *Store) certificateTXTResolver() certificates.DNSResolver {
	if s.certificateResolver != nil {
		return s.certificateResolver
	}
	return net.DefaultResolver
}

func (s *Store) recoverDNSCreate(ctx context.Context, client certificates.DNSClient, c *certificateChallengeState) error {
	// DNSPod documents a short index delay and recommends retrying record
	// searches after 30 seconds. A cancellation may arrive sooner than the
	// normal worker backoff; retain the intent until that search is meaningful.
	if client.Provider == "dnspod" && c.CreateStarted != nil && time.Since(*c.CreateStarted) < 30*time.Second {
		return errors.New("DNSPod 创建结果尚在索引中，请稍后重试")
	}
	// Legacy intents predate zone snapshots. Resolve their saved zone only;
	// never use a newly selected zone for an uncertain historical write.
	zone := c.Zone.ID
	if zone == "" {
		if client.Credentials.Zone == "" {
			return errors.New("旧订单的 DNS 区域回执缺失，已保留记录，请检查原订单")
		}
		resolved, resolveErr := client.Resolve(ctx, client.Credentials.Zone)
		if resolveErr != nil {
			return resolveErr
		}
		if !strings.EqualFold(strings.TrimSuffix(client.Credentials.Zone, "."), resolved.Name) {
			return errors.New("旧订单的原 DNS 区域已不可用，已保留记录，请检查原订单")
		}
		c.Zone = resolved
		zone = resolved.ID
	}
	records, err := client.FindInZone(ctx, zone, c.dnsName(), c.Public.Value)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, id := range c.BeforeIDs {
		known[id] = true
	}
	created := []certificates.DNSRecord{}
	for _, r := range records {
		if !known[r.ID] {
			created = append(created, r)
		}
	}
	if len(created) > 1 {
		return errors.New("DNS 创建结果不明确，保留记录并等待人工检查")
	}
	if len(created) == 1 {
		c.Record = created[0]
	}
	c.CreatePending = false
	c.CreateStarted = nil
	return nil
}

func (c certificateChallengeState) dnsName() string {
	if c.TargetName != "" {
		return c.TargetName
	}
	return c.Public.Name
}
