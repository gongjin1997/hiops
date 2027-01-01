package ops

import (
	"database/sql"
)

type Service struct {
	DB            *sql.DB
	CredentialKey string
}
