package api

import (
	"net/http"
	"path"
	"strconv"

	"hiops/internal/deploy/foundation"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

func (s *Service) handleFoundationMedia(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	ctx, plan := r.Context(), r.PathValue("id")
	var in foundation.FoundationMediaInput
	if r.Method == http.MethodPost && !readBody(w, r, &in, false) {
		return
	}
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if err := repositoryAccess(ctx, tx, scope.env, scope.actor.ID, false); err != nil {
		repositoryStepError(w, err)
		return
	}
	detail := map[string]any{"templateId": plan}
	if r.Method == http.MethodDelete {
		id := r.PathValue("mediaId")
		if err := foundation.ArchiveMedia(ctx, tx, scope.env, plan, id); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		if scope.commit(w, r, tx, "deploy.foundation.media.archive", id, detail) {
			httpx.WriteJSON(w, 200, FoundationRemoval{Archived: true})
		}
		return
	}
	m, err := foundation.AddMedia(ctx, tx, scope.env, plan, in)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	detail["arch"], detail["distribution"], detail["files"] = m.Arch, m.Distribution, len(m.Files)
	if scope.commit(w, r, tx, "deploy.foundation.media.add", m.ID, detail) {
		httpx.WriteJSON(w, http.StatusCreated, m)
	}
}

// Resolve the installer directory per instance. Every file uses the normal
// repository dispatch, its permissions, integrity check and resumable download.
func stageMedia(t *TemplateRecord, m *foundation.Installation) {
	install := &t.Steps[0]
	steps := make([]TemplateStep, 0, len(m.Files)+len(t.Steps))
	for i, file := range m.Files {
		key := "media-" + strconv.Itoa(i+1)
		steps = append(steps, TemplateStep{Key: key, Name: "分发安装文件 " + strconv.Itoa(i+1), Type: "sendFile",
			Config: map[string]any{"hosts": install.Config["hosts"], "user": install.Config["execUser"],
				"repositoryFileId": file.ID, "repositoryFileSha256": file.SHA256, "targetPath": path.Join(m.Dir, file.Name)}})
		install.DependsOn = append(install.DependsOn, key)
	}
	t.Steps = append(steps, t.Steps...)
}
