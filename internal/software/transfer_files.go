package software

import (
	"hiops/internal/httpx"
	"hiops/internal/store"
	"path"
	"strings"
)

const TransferPrefix = httpx.LegacyPrefix + "/opsFile/api/fileManager/"
const TransferSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `transfer_batch(
 appid text NOT NULL, file_id text NOT NULL, pathname text NOT NULL, size bigint NOT NULL CHECK(size>0),
 complete boolean NOT NULL DEFAULT false,created_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(appid,file_id));
CREATE TABLE ` + store.BootstrapTablePrefix + `transfer_chunk(
 appid text NOT NULL,file_id text NOT NULL,part integer NOT NULL CHECK(part>=0),sha256 bytea NOT NULL,contents bytea,
 PRIMARY KEY(appid,file_id,part),FOREIGN KEY(appid,file_id) REFERENCES ` + store.BootstrapTablePrefix + `transfer_batch ON DELETE CASCADE);
CREATE TABLE ` + store.BootstrapTablePrefix + `transfer_file(appid text NOT NULL,pathname text NOT NULL,contents bytea NOT NULL,sha256 bytea NOT NULL,
 owner_id text NOT NULL,updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(appid,pathname));`

type transferIssue string

func (e transferIssue) Error() string { return string(e) }

// Directory names are data: even historic absolute paths remain in the
// current environment's file store and are never resolved on the Go host.
func logicalPath(raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\x00\r\n\\") {
		return "", transferIssue("文件路径无效")
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return "", transferIssue("文件路径无效")
		}
	}
	return path.Clean("/" + strings.TrimPrefix(raw, "/")), nil
}
