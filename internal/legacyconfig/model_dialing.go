package legacyconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"liveops/internal/gaiaprovider"
	"net/http"
	"os"
	"strings"
	"time"
)

type dialingProvider struct {
	URL    string
	Client *http.Client
}

func configuredDialingProvider() dialingProvider {
	return dialingProvider{URL: strings.TrimSpace(os.Getenv("LIVEOPS_CONFIG_DIALING_REPORT_URL"))}
}

func (p dialingProvider) report(ctx context.Context, app, name string) (string, error) {
	return (gaiaprovider.Reports{CreateURL: p.URL, Client: p.Client}).Create(ctx, app, name, nil)
}

func (s service) requestModelDialing(r *http.Request) response {
	app, problem := appID(r)
	if problem != nil {
		return *problem
	}
	actor, problem := userID(r)
	if problem != nil {
		return *problem
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		return fail("id不能为空")
	}
	ctx := r.Context()
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(m.name,'')
 FROM config_model_deploy d JOIN config_model m ON m.id=d.model_id AND m.app_id=d.app_id
 WHERE d.id=$1 AND d.app_id=$2`, id, app).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return legacyError("部署记录不存在")
	}
	if err != nil {
		return databaseFailure()
	}
	job, providerErr := s.dialing.report(ctx, app, name)
	outcome := modelObject{"status": "success", "msg": "发起拨测成功", "jobId": job}
	if providerErr != nil {
		outcome = modelObject{"status": "fail", "msg": "发起拨测失败", "errorInfo": providerErr.Error()}
	}
	encoded, err := json.Marshal(outcome)
	if err != nil {
		return systemFailure()
	}
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	result, err := s.db.ExecContext(storeCtx, `UPDATE config_model_deploy
 SET dialing_result=$3,last_updated_by=$4,last_updated_time=now()
 WHERE id=$1 AND app_id=$2`, id, app, string(encoded), actor)
	if err != nil {
		return databaseFailure()
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return fail("部署记录不存在")
	}
	if providerErr != nil {
		return legacyError("发起拨测失败")
	}
	return success(nil)
}
