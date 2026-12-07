package legacycmdb

import "net/http"

func (s service) refreshMasterInventory(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		writeJSON(w, r, success(nil))
		return
	}
	environment := r.PathValue("project")
	if environment == "" || s.refreshMasters == nil {
		writeJSON(w, r, failure(invalid("未配置当前环境的主节点管理")))
		return
	}
	if err := s.refreshMasters(r.Context(), environment); err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	writeJSON(w, r, success(nil))
}
