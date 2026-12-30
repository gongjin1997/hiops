package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"time"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// Certificate tracks TLS/service certificates and expiry alerts in an environment.
type Certificate struct {
	ID            string    `json:"id"`
	EnvID         string    `json:"envId"`
	Name          string    `json:"name"`
	ServiceName   string    `json:"serviceName,omitempty"`
	Subject       string    `json:"subject,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
	DaysRemaining int       `json:"daysRemaining"`
	ExpiryStatus  string    `json:"expiryStatus"` // "ok", "expiring_soon", "expired"
	UpdatedBy     string    `json:"updatedBy,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// UpsertCertificateRequest registers or updates one TLS/service certificate expiration record.
type UpsertCertificateRequest struct {
	ID          string    `json:"id,omitempty" label:"证书编号" desc:"新建不填，编辑时与原更新时间一并提交"`
	UpdatedAt   time.Time `json:"updatedAt,omitempty" label:"原更新时间" desc:"编辑时原样提交列表中的更新时间"`
	Name        string    `json:"name" label:"证书名称" required:"true" minLength:"1" maxLength:"128"`
	ServiceName string    `json:"serviceName,omitempty" label:"关联服务" maxLength:"128"`
	Subject     string    `json:"subject,omitempty" label:"证书主题" maxLength:"256"`
	ExpiresAt   time.Time `json:"expiresAt" label:"过期时间" required:"true"`
}

type CertificateList struct {
	Items []Certificate `json:"items" required:"true" label:"本环境登记的证书"`
}

func (a API) registerCertificates(m *http.ServeMux) {
	const route = "/config-center/certificates"
	a.Handle(m, http.MethodGet, route, perm.PermConfigItemRead, "查询证书到期提醒", a.certificates, nil, CertificateList{})
	httpx.RegisterEnvAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: route, Permission: perm.PermConfigItemWrite, Tag: a.Tag,
		Summary: "登记证书或更新到期信息", Request: UpsertCertificateRequest{}, Response: Certificate{}, Idempotent: true,
	}, a.saveCertificate)
}

func (a API) certificates(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	if _, ok = httpx.ReadSingleQuery(w, r); !ok {
		return
	}
	items, err := ListCertificates(r.Context(), scope.DB, scope.Env)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CertificateList{Items: items})
}

func (a API) saveCertificate(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	var in UpsertCertificateRequest
	if !ok || !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	var fe httpx.FieldErrors
	in.Name = fe.Name("name", "证书名称", in.Name, 128)
	in.Subject = fe.Line("subject", "证书主题", in.Subject, 256)
	in.ServiceName = fe.Line("serviceName", "关联服务", in.ServiceName, 128)
	if in.ExpiresAt.IsZero() {
		fe.Add("expiresAt", "证书过期时间不能为空")
	}
	if (in.ID == "") != in.UpdatedAt.IsZero() {
		fe.Add("updatedAt", "编辑证书时需要原编号和更新时间")
	}

	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx, envID, actorID := r.Context(), scope.Env, scope.Actor.ID
	var saved Certificate
	if scope.Write(w, r, "证书不存在", func(tx *sql.Tx) error {
		var row *sql.Row
		if in.ID == "" {
			row = tx.QueryRowContext(ctx, `INSERT INTO config_certificates(id,environment_id,name,service_name,subject,expires_at,updated_by)
            VALUES($1,$2,$3,$4,$5,$6,$7)
            ON CONFLICT(environment_id,name) DO NOTHING RETURNING `+certificateColumns,
				store.UID(), envID, in.Name, in.ServiceName, in.Subject, in.ExpiresAt.UTC(), actorID)
		} else {
			row = tx.QueryRowContext(ctx, `UPDATE config_certificates SET service_name=$4,subject=$5,expires_at=$6,updated_by=$7,
            updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
            WHERE id=$1 AND environment_id=$2 AND name=$3 AND updated_at=$8 RETURNING `+certificateColumns,
				in.ID, envID, in.Name, in.ServiceName, in.Subject, in.ExpiresAt.UTC(), actorID, in.UpdatedAt)
		}
		var err error
		saved, err = scanCertificate(row, time.Now().UTC())
		if errors.Is(err, sql.ErrNoRows) {
			if in.ID == "" {
				return httpx.Reject(http.StatusConflict, "已有同名证书，请从列表编辑。")
			}
			return httpx.Reject(http.StatusConflict, "证书登记信息已变化，请重新打开后编辑。")
		}
		if err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "config.certificate.upsert", saved.Name, map[string]any{"expiresAt": saved.ExpiresAt.UTC().Format(time.RFC3339), "serviceName": saved.ServiceName})
	}) {
		httpx.WriteJSON(w, http.StatusCreated, saved)
	}
}

const certificateColumns = "id, environment_id, name, service_name, subject, expires_at, updated_by, updated_at"

func scanCertificate(row interface{ Scan(...any) error }, now time.Time) (Certificate, error) {
	var c Certificate
	if err := row.Scan(&c.ID, &c.EnvID, &c.Name, &c.ServiceName, &c.Subject, &c.ExpiresAt, &c.UpdatedBy, &c.UpdatedAt); err != nil {
		return Certificate{}, err
	}
	remaining := c.ExpiresAt.Sub(now)
	c.DaysRemaining = int(math.Ceil(remaining.Hours() / 24))
	switch {
	case remaining <= 0:
		c.ExpiryStatus = "expired"
	case remaining <= 30*24*time.Hour:
		c.ExpiryStatus = "expiring_soon"
	default:
		c.ExpiryStatus = "ok"
	}
	return c, nil
}

// Use the caller’s connection so expiry checks can share a precheck snapshot.
func ListCertificates(ctx context.Context, q store.Queryer, envID string) ([]Certificate, error) {
	now := time.Now().UTC()
	return store.Rows(ctx, q, func(row *sql.Rows, c *Certificate) error {
		var err error
		*c, err = scanCertificate(row, now)
		return err
	}, `SELECT `+certificateColumns+` FROM config_certificates WHERE environment_id=$1 ORDER BY expires_at ASC,name ASC`, envID)
}
