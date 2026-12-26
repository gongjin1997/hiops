package runconfig

import (
	"hiops/internal/deploy/contract"
)

func ModelTaskMember(job contract.Document, id, kind string) bool {
	for _, ref := range job.Objects("taskList") {
		if ref.String("taskId") == id && ref.String("taskType") == kind {
			return true
		}
	}
	return false
}
