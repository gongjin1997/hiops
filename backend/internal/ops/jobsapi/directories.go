package jobsapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type CollectionDirectoryInput struct {
	Name string `json:"name" label:"收集目录名称" required:"true" maxLength:"128"`
	Path string `json:"path" label:"节点上的目录绝对路径" required:"true"`
}
type CollectionDirectoryCandidate struct {
	ID       string `json:"id" required:"true"`
	Name     string `json:"name" required:"true"`
	Revision int64  `json:"revision" required:"true"`
}
type CollectionDirectory struct {
	CollectionDirectoryCandidate
	Path string `json:"path" required:"true"`
}
type CollectionDirectoryList struct {
	Items []CollectionDirectory `json:"items" required:"true"`
}
type CollectionDirectoryChoices struct {
	Items []CollectionDirectoryCandidate `json:"items" required:"true"`
}
type CollectionDirectoryRevision struct {
	Revision int64 `json:"revision" label:"目录授权修订号" required:"true"`
}
type DirectoryRevocation struct {
	ID       string `json:"id" required:"true"`
	Revision int64  `json:"revision" required:"true"`
}

func (s *Service) directoryRoutes(reg func(httpx.RouteSpec, http.HandlerFunc)) {
	const base = "/environments/{environment}/ops/file-collect/directories"
	add := func(method, path, id, summary, permission string, in, out any, h http.HandlerFunc) {
		reg(httpx.RouteSpec{Method: method, Pattern: base + path, Permission: permission, Scope: httpx.ScopeEnvironment, OperationID: id, Summary: summary, Tag: "ops", Request: in, Response: out, Idempotent: method != "GET"}, h)
	}
	add("GET", "", "listCollectionDirectories", "查看本环境已授权的收集目录", perm.PermEnvSettingsWrite, nil, CollectionDirectoryList{}, s.directoryList(true))
	add("GET", "/candidates", "listCollectionDirectoryCandidates", "选择本环境可用的收集目录", perm.PermOpsCollectExecute, nil, CollectionDirectoryChoices{}, s.directoryList(false))
	add("POST", "", "createCollectionDirectory", "登记本环境收集目录", perm.PermEnvSettingsWrite, CollectionDirectoryInput{}, CollectionDirectory{}, s.changeDirectory)
	add("DELETE", "/{id}", "revokeCollectionDirectory", "按修订撤销本环境收集目录", perm.PermEnvSettingsWrite, CollectionDirectoryRevision{}, DirectoryRevocation{}, s.changeDirectory)
}

func (s *Service) directoryActor(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	a, ok := s.ProjectAuth(w, r, minimum)
	if !ok {
		return a, false
	}
	if store.SubjectTypeFromContext(r.Context()) == store.SubjectTypePersonalToken {
		httpx.Fail(w, 403, "收集目录需要本人登录会话")
		return a, false
	}
	return a, true
}

func (s *Service) directoryList(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		minimum := perm.LevelOperate
		if admin {
			minimum = perm.LevelManage
		}
		if _, ok := s.directoryActor(w, r, minimum); !ok {
			return
		}
		rows, err := s.ControlDB.QueryContext(r.Context(), `SELECT id,name,revision,CASE WHEN $2 THEN root_path ELSE '' END
 FROM ops_collection_directories WHERE environment_id=$1 AND revoked_at IS NULL ORDER BY name,id`, r.PathValue("environment"), admin)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer rows.Close()
		full := CollectionDirectoryList{Items: []CollectionDirectory{}}
		choices := CollectionDirectoryChoices{Items: []CollectionDirectoryCandidate{}}
		for rows.Next() {
			var item CollectionDirectory
			if err = rows.Scan(&item.ID, &item.Name, &item.Revision, &item.Path); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if admin {
				full.Items = append(full.Items, item)
			} else {
				choices.Items = append(choices.Items, item.CollectionDirectoryCandidate)
			}
		}
		if err = rows.Err(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if admin {
			httpx.WriteJSON(w, 200, full)
		} else {
			httpx.WriteJSON(w, 200, choices)
		}
	}
}

func (s *Service) changeDirectory(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.directoryActor(w, r, perm.LevelManage)
	if !ok {
		return
	}
	create := r.Method == "POST"
	env := r.PathValue("environment")
	var in CollectionDirectoryInput
	var rev CollectionDirectoryRevision
	if create {
		if !httpx.DecodeLimit(w, r, &in, 8<<10) {
			return
		}
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" || utf8.RuneCountInString(in.Name) > 128 || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 || strings.ContainsAny(in.Name, "/\\") {
			httpx.FailField(w, "name", "请填写不含路径的目录名称，最多 128 个字符")
			return
		}
		if !agentproto.ValidCollectionDirectory(in.Path) {
			httpx.FailField(w, "path", "请填写规范的绝对路径，例如 /var/log 或 /etc，结尾不带斜杠")
			return
		}
	} else {
		if !httpx.DecodeLimit(w, r, &rev, 1024) {
			return
		}
		if rev.Revision < 1 {
			httpx.FailField(w, "revision", "请提供目录当前修订")
			return
		}
	}
	ctx := r.Context()
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = iam.LockProjectSession(r, tx, actor.ID, env, perm.LevelManage); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	var result any
	var entry CollectionDirectory
	action, status := "grant", http.StatusCreated
	if create {
		entry.ID, entry.Name, entry.Path, entry.Revision = store.UID(), in.Name, in.Path, 1
		_, err = tx.ExecContext(ctx, `INSERT INTO ops_collection_directories(id,environment_id,name,root_path,created_by) VALUES($1,$2,$3,$4,$5)`, entry.ID, env, in.Name, in.Path, actor.ID)
		var pg *pq.Error
		if errors.As(err, &pg) && pg.Code == "23505" {
			if strings.Contains(pg.Constraint, "root_path") {
				httpx.FailField(w, "path", "这个目录已经登记过")
			} else {
				httpx.FailField(w, "name", "这个环境里已经有同名的目录")
			}
			return
		}
		result = entry
	} else {
		action, status = "revoke", http.StatusOK
		entry.ID = r.PathValue("id")
		err = tx.QueryRowContext(ctx, `UPDATE ops_collection_directories SET revoked_at=clock_timestamp(),revoked_by=$3,revision=revision+1
 WHERE environment_id=$1 AND id=$2 AND revision=$4 AND revoked_at IS NULL RETURNING revision`, env, entry.ID, actor.ID, rev.Revision).Scan(&entry.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			var exists bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_collection_directories WHERE environment_id=$1 AND id=$2)`, env, entry.ID).Scan(&exists); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if exists {
				httpx.Fail(w, 409, "目录授权已变化，请刷新后重新选择")
			} else {
				httpx.Fail(w, 404, "本环境不存在该目录授权")
			}
			return
		}
		result = DirectoryRevocation{entry.ID, entry.Revision}
	}
	if err == nil {
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: "user", ActorID: actor.ID, Action: "ops.file_collect.directory." + action, ResourceType: "ops", ResourceID: entry.ID, Outcome: "success", Detail: map[string]any{"revision": entry.Revision}})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, status, result)
}
