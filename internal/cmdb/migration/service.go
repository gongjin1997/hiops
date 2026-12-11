package migration

import (
	"database/sql"

	"hiops/internal/cmdb/collect"
)

type Service = service

type service struct {
	DB        *sql.DB
	Collector collect.Service
}
