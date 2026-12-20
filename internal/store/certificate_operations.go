package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/qimaoww/qcontrolhub/internal/certificates"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Only the digest of the submitted input belongs to a receipt. In particular,
// never store a PEM pair, credentials or randomly generated key in the receipt.
type CertificateSubmission struct {
	Certificate core.Certificate
	Pair        certificates.Pair
	Days        int
	RenewID     string
}

type CertificateOperation struct {
	OperationID   string `json:"operation_id"`
	CertificateID string `json:"certificate_id"`
	OrderID       string `json:"order_id,omitempty"`
	Status        string `json:"status"`
	Reused        bool   `json:"reused,omitempty"`
}

func (s *Store) CertificateOperation(ctx context.Context, id string) (CertificateOperation, error) {
	if !clientOperationID.MatchString(id) {
		return CertificateOperation{}, ErrInvalid
	}
	owner := certificateActor(ctx)
	key, _ := apiKeyTaskIdentity(ctx)
	var receipt CertificateOperation
	// Never substitute the most recent order for the actual submitted one.
	err := s.pool.QueryRow(ctx, `SELECT r.operation_id,r.certificate_id,r.order_id,
	 CASE WHEN r.order_id='' THEN 'issued' WHEN o.status='queued' AND o.stage='retry' THEN 'retrying'
	 ELSE COALESCE(o.status,'unknown') END
	 FROM certificate_operation_receipts r JOIN panel_certificates c ON c.id=r.certificate_id AND c.owner_id=r.owner_id
	 LEFT JOIN certificate_orders o ON o.id=r.order_id AND o.certificate_id=c.id AND o.owner_id=r.owner_id
	 WHERE r.owner_id=$1 AND r.api_key_id=$2 AND r.operation_id=$3
	 AND (NOT starts_with(r.owner_id,'usr_') OR EXISTS(SELECT 1 FROM panel_users u WHERE u.id=r.owner_id AND NOT u.disabled))`, owner, key, id).
		Scan(&receipt.OperationID, &receipt.CertificateID, &receipt.OrderID, &receipt.Status)
	if err != nil {
		return CertificateOperation{}, mapError(err)
	}
	return receipt, nil
}

func (s *Store) SubmitCertificate(ctx context.Context, id string, input CertificateSubmission) (core.Certificate, CertificateOperation, error) {
	var item core.Certificate
	var receipt CertificateOperation
	if id == "" {
		item, err := s.issueCertificate(ctx, input)
		return item, receipt, err
	}
	if !clientOperationID.MatchString(id) {
		return item, receipt, ErrInvalid
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return item, receipt, err
	}
	digest := sha256.Sum256(raw)
	owner := certificateActor(ctx)
	key, _ := apiKeyTaskIdentity(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return item, receipt, err
	}
	defer tx.Rollback(ctx)
	// Use the existing transaction-aware pool: create/renew run in savepoints,
	// including inside the API key authorization transaction.
	ctx = context.WithValue(ctx, requestTransactionKey{}, tx)
	if err = lockAgentUser(ctx, tx); err != nil {
		return item, receipt, err
	}
	claim, err := tx.Exec(ctx, `INSERT INTO certificate_operation_receipts(owner_id,api_key_id,operation_id,payload_hash)
	 VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, owner, key, id, digest[:])
	if err != nil {
		return item, receipt, err
	}
	if claim.RowsAffected() == 0 {
		// A write-only Key cannot compare a submitted digest or recover a
		// certificate after losing read access.
		if auth, ok := ctx.Value(apiKeyAuthContextKey{}).(apiKeyAuth); ok && !core.HasPermission(auth.Effective, core.PermissionCertificatesRead) {
			return item, receipt, ErrForbidden
		}
		var prior []byte
		if err = tx.QueryRow(ctx, `SELECT payload_hash FROM certificate_operation_receipts WHERE owner_id=$1 AND api_key_id=$2 AND operation_id=$3`, owner, key, id).Scan(&prior); err != nil {
			return item, receipt, err
		}
		if !bytes.Equal(prior, digest[:]) {
			return item, receipt, fmt.Errorf("%w: certificate operation input changed", ErrConflict)
		}
		receipt, err = s.CertificateOperation(ctx, id)
		if err != nil {
			return item, receipt, err
		}
		receipt.Reused = true
		if input.RenewID != "" {
			return core.Certificate{ID: receipt.CertificateID}, receipt, nil
		}
		item, err = s.GetCertificate(ctx, receipt.CertificateID)
		return item, receipt, err
	}
	item, err = s.issueCertificate(ctx, input)
	if err != nil {
		return item, receipt, err
	}
	receipt = CertificateOperation{OperationID: id, CertificateID: item.ID, Status: "issued"}
	if input.RenewID != "" || input.Certificate.Source == "acme" {
		// The unique active order is still invisible outside this transaction.
		err = tx.QueryRow(ctx, `SELECT id,status FROM certificate_orders WHERE certificate_id=$1 AND owner_id=$2 AND status='queued'`, item.ID, owner).Scan(&receipt.OrderID, &receipt.Status)
		if err != nil {
			return item, receipt, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE certificate_operation_receipts SET certificate_id=$4,order_id=$5
	 WHERE owner_id=$1 AND api_key_id=$2 AND operation_id=$3`, owner, key, id, item.ID, receipt.OrderID)
	if err != nil {
		return item, receipt, err
	}
	return item, receipt, tx.Commit(ctx)
}

func (s *Store) issueCertificate(ctx context.Context, input CertificateSubmission) (core.Certificate, error) {
	if input.RenewID != "" {
		return core.Certificate{ID: input.RenewID}, s.RenewCertificate(ctx, input.RenewID)
	}
	item := input.Certificate
	switch item.Source {
	case "acme":
		return s.CreateACMECertificate(ctx, item)
	case "import":
		return s.SaveCertificatePair(ctx, "", item.Name, item.Source, input.Pair)
	case "self-signed":
		pair, err := certificates.SelfSigned(item.Domains, item.KeyType, input.Days)
		if err != nil {
			return core.Certificate{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return s.SaveCertificatePair(ctx, "", item.Name, item.Source, pair)
	default:
		return core.Certificate{}, fmt.Errorf("%w: 请选择 ACME、导入或自签来源", ErrInvalid)
	}
}
