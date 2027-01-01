package scriptread

const (
	Approved = "approved"
	Revoked  = "revoked"
)

func StatusLabel(status string) string {
	switch status {
	case Approved:
		return "已登记"
	case Revoked:
		return "已撤销"
	default:
		return "未登记"
	}
}
