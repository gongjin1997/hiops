package legacyconfig

import (
	"context"
	"database/sql"
	"errors"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacymodel"
	"net/http"

	"strings"

	"time"
)

type service struct {
	db                 *sql.DB
	environmentOptions legacydelivery.Options
	dialing            dialingProvider
	iac                IaCProvider
	iacModelPaths      iaCModelPaths
}

const (
	configWriteLock int64 = 785821901649
	envWriteLock    int64 = 785821901650
)

func (s service) write(ctx context.Context, lock int64, f func(*sql.Tx) (response, error)) response {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return databaseFailure()
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lock); err != nil {
		return databaseFailure()
	}
	res, err := f(tx)
	if errors.Is(err, errConfigSnapshot) {
		return systemFailure()
	}
	if err != nil || tx.Commit() != nil {
		return databaseFailure()
	}
	return res
}

func (s service) getCfg(r *http.Request) response {
	q := r.URL.Query()
	if err := validateQuery(q, configQueryFields); err != nil {
		return *err
	}
	filter := configRecord{
		id: queryString(q, "id"), name: queryString(q, "name"), code: queryString(q, "code"),
		description: queryString(q, "description"), configType: queryString(q, "type"),
		config: queryString(q, "config"), version: queryString(q, "version"), auditColumns: queryAudit(q),
	}
	rows, err := readConfigs(r.Context(), s.db, filter)
	if err != nil {
		return databaseFailure()
	}
	views := make([]configView, 0, len(rows))
	for _, row := range rows {
		views = append(views, configView{configValues: row.view()})
	}
	return success(views)
}

func (s service) createCfg(r *http.Request) response {
	row, problem := configBody(r)
	if problem != nil {
		return *problem
	}
	ctx := r.Context()
	res := s.write(ctx, configWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readConfigs(ctx, tx, configRecord{name: row.name, configType: row.configType})
		if err != nil || len(rows) > 0 {
			return fail("配置类型与名称已存在"), err
		}
		rows, err = readConfigs(ctx, tx, configRecord{code: row.code})
		if err != nil || len(rows) > 0 {
			return fail("配置编码已存在"), err
		}
		if problem := checkConfig(value(row.config), value(row.configType)); problem != nil {
			return *problem, nil
		}
		id, err := legacymodel.NewID()
		if err != nil {
			return systemFailure(), nil
		}
		row.id = &id
		if !strings.ContainsFunc(value(row.version), func(c rune) bool { return !javaWhitespace(c) }) {
			row.version = new("0.0.0.0")
		}
		actor, problem := userID(r)
		if problem != nil {
			return *problem, nil
		}
		row.auditColumns = newAudit(actor)
		return success(nil), insertConfig(ctx, tx, row)
	})
	if res.Code != "200" {
		return res
	}
	// The original create method commits its head before rereading it for history.
	res, err := saveConfigSnapshot(ctx, s.db, s.db, row.id, r.Header.Get("userid"))
	if errors.Is(err, errConfigSnapshot) {
		return systemFailure()
	}
	if err != nil {
		return databaseFailure()
	}
	return res
}

func (s service) deleteCfg(r *http.Request) response {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := queryString(r.URL.Query(), "id")
	return s.write(ctx, configWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readConfigs(ctx, tx, configRecord{id: id})
		if err != nil || len(rows) == 0 {
			return fail("应用配置不存在"), err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM config_cfg WHERE id=$1`, id)
		return success(nil), err
	})
}

func (s service) updateCfg(r *http.Request) response {
	row, problem := configBody(r)
	if problem != nil {
		return *problem
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return s.write(ctx, configWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readConfigs(ctx, tx, configRecord{id: row.id})
		if err != nil || len(rows) == 0 {
			return fail("应用服务配置不存在"), err
		}
		old := rows[0]
		if value(row.configType) != value(old.configType) {
			return fail("应用服务配置类型不允许修改"), nil
		}
		rows, err = readConfigs(ctx, tx, configRecord{name: row.name, configType: row.configType})
		if err != nil || len(rows) > 0 && value(row.name) != value(old.name) {
			return fail("应用服务配置类型与名称已存在"), err
		}
		if problem := checkConfig(value(row.config), value(row.configType)); problem != nil {
			return *problem, nil
		}
		actor, problem := userID(r)
		if problem != nil {
			return *problem, nil
		}
		row.lastUpdatedBy, row.lastUpdatedTime = &actor, new(currentTime())
		if err := updateConfig(ctx, tx, row); err != nil {
			return response{}, err
		}
		return saveConfigSnapshot(ctx, tx, tx, row.id, actor)
	})
}

func saveConfigSnapshot(ctx context.Context, reader dbQuery, writer dbWrite, lookupID *string, actor string) (response, error) {
	rows, err := readConfigs(ctx, reader, configRecord{id: lookupID})
	if err != nil {
		return response{}, err
	}
	if len(rows) == 0 {
		return response{}, errConfigSnapshot
	}
	id, err := legacymodel.NewID()
	if err != nil {
		return response{}, err
	}
	return success(nil), insertConfigHistory(ctx, writer, id, rows[0], actor)
}

var errConfigSnapshot = errors.New("应用配置不存在,无法保存历史版本记录!")

func (s service) getCfgHistory(r *http.Request) response {
	q := r.URL.Query()
	if err := validateQuery(q, historyQueryFields); err != nil {
		return *err
	}
	rows, err := listConfigHistory(r.Context(), s.db, queryAudit(q))
	return historyResponse(rows, err)
}

func (s service) getLatestVersionCfg(r *http.Request) response {
	rows, err := latestConfigHistory(r.Context(), s.db, queryString(r.URL.Query(), "cId"))
	return historyResponse(rows, err)
}

func historyResponse(rows []configHistory, err error) response {
	if err != nil {
		return databaseFailure()
	}
	views := make([]configHistoryView, 0, len(rows))
	for _, row := range rows {
		views = append(views, configHistoryView{CID: value(row.cid), configValues: row.view()})
	}
	return success(views)
}

func (s service) getEnv(r *http.Request) response {
	q := r.URL.Query()
	page, errPage := queryInteger(q, "pageNum")
	size, errSize := queryInteger(q, "pageSize")
	if errPage != nil || errSize != nil {
		return systemFailure()
	}
	if problem := validateQuery(q, envQueryFields); problem != nil {
		return *problem
	}
	if page == nil || size == nil {
		return systemFailure()
	}
	if *page <= 0 || *size <= 0 {
		return legacyError("分页参数异常")
	}
	if _, problem := appID(r); problem != nil {
		return *problem
	}
	isPushed, _ := queryInteger(q, "isPushed")
	filter := envRecord{
		id: queryString(q, "id"), name: queryString(q, "name"), code: queryString(q, "code"),
		description: queryString(q, "description"), isPushed: isPushed,
		configList: joinConfigIDs(queryStringList(q, "configList")), auditColumns: queryAudit(q),
	}
	rows, err := readEnvs(r.Context(), s.db, filter, *page, *size)
	if err != nil {
		return databaseFailure()
	}
	views := make([]envView, 0, len(rows))
	for _, row := range rows {
		views = append(views, row.view())
	}
	return success(envPage{List: views, PageNum: 1, PageSize: len(views), Total: len(views), TotalPage: 1})
}

func (s service) createEnv(r *http.Request) response {
	row, problem := envBody(r)
	if problem != nil {
		return *problem
	}
	ctx := r.Context()
	return s.write(ctx, envWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readEnvs(ctx, tx, envRecord{name: row.name}, 0, 0)
		if err != nil || len(rows) != 0 {
			return fail("环境名称已存在"), err
		}
		rows, err = readEnvs(ctx, tx, envRecord{code: row.code}, 0, 0)
		if err != nil || len(rows) != 0 {
			return fail("环境编码已存在"), err
		}
		appid, problem := appID(r)
		if problem != nil {
			return *problem, nil
		}
		actor, problem := userID(r)
		if problem != nil {
			return *problem, nil
		}
		id, err := legacymodel.NewID()
		if err != nil {
			return systemFailure(), nil
		}
		row.id, row.appid = &id, &appid
		row.auditColumns = newAudit(actor)
		row.version, row.isPushed = new(int32(1)), new(int32(0))
		return success(nil), insertEnv(ctx, tx, row)
	})
}

func (s service) deleteEnv(r *http.Request) response {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id := queryString(r.URL.Query(), "id")
	return s.write(ctx, envWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readEnvs(ctx, tx, envRecord{id: id}, 0, 0)
		if err != nil || len(rows) == 0 {
			return fail("环境不存在"), err
		}
		res, err := saveEnvSnapshot(ctx, tx, rows[0], r)
		if err != nil || res.Code != "200" {
			return res, err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM config_env WHERE id=$1`, id)
		return res, err
	})
}

func (s service) updateEnv(r *http.Request) response {
	row, problem := envBody(r)
	if problem != nil {
		return *problem
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return s.write(ctx, envWriteLock, func(tx *sql.Tx) (response, error) {
		rows, err := readEnvs(ctx, tx, envRecord{id: row.id}, 0, 0)
		if err != nil || len(rows) == 0 {
			return fail("环境不存在"), err
		}
		old := rows[0]
		rows, err = readEnvs(ctx, tx, envRecord{name: row.name}, 0, 0)
		if err != nil || len(rows) > 0 && value(old.name) != value(row.name) {
			return fail("环境名称已存在"), err
		}
		res, err := saveEnvSnapshot(ctx, tx, old, r)
		if err != nil || res.Code != "200" {
			return res, err
		}
		var version int32
		if old.version != nil {
			version = *old.version + 1
		}
		row.version, row.isPushed = &version, new(int32(0))
		row.lastUpdatedBy, row.lastUpdatedTime = new(r.Header.Get("userid")), new(currentTime())
		return res, updateEnv(ctx, tx, row)
	})
}

func saveEnvSnapshot(ctx context.Context, tx *sql.Tx, row envRecord, r *http.Request) (response, error) {
	id, err := legacymodel.NewID()
	if err != nil {
		return systemFailure(), nil
	}
	actor, problem := userID(r)
	if problem != nil {
		return *problem, nil
	}
	return success(nil), insertEnvHistory(ctx, tx, id, row, actor)
}

func newAudit(actor string) auditColumns {
	now := currentTime()
	return auditColumns{createdBy: &actor, lastUpdatedBy: &actor, createdTime: &now, lastUpdatedTime: &now}
}

func currentTime() time.Time { return legacymodel.CurrentTime().Truncate(time.Millisecond) }

func appID(r *http.Request) (string, *response) {
	appid := ""
	for _, name := range []string{"ops-appid", "X-USER-APPID", "appid"} {
		header := r.Header.Get(name)
		if strings.TrimFunc(header, func(c rune) bool { return c <= ' ' }) == "" {
			continue
		}
		if appid != "" && appid != header {
			return "", new(legacyError("上下文应用id找不到"))
		}
		appid = header
	}
	if appid == "" {
		return "", new(legacyError("上下文应用id找不到"))
	}
	return appid, nil
}

func userID(r *http.Request) (string, *response) {
	userid := r.Header.Get("userid")
	if strings.TrimFunc(userid, func(c rune) bool { return c <= ' ' }) == "" {
		return "", new(legacyError("上下文用户id找不到"))
	}
	return userid, nil
}
