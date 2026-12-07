package legacyagent

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"strings"

	"github.com/xuri/excelize/v2"
)

func (s Service) uploadAgents(r *http.Request, _ doc) (doc, error) {
	file, head, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		return fail("上传模板文件为空！"), nil
	}
	defer file.Close()
	ext := strings.ToLower(path.Ext(head.Filename))
	if ext != ".xlsx" && ext != ".xls" {
		return fail("模板文件必须是xls或xlsx"), nil
	}
	// The original reader opens the first OOXML worksheet, including files with the old suffix.
	book, err := excelize.OpenReader(file, excelize.Options{UnzipSizeLimit: 48 << 20, UnzipXMLSizeLimit: 16 << 20, RawCellValue: true})
	if err != nil {
		return fail("upload agent fail!"), nil
	}
	defer book.Close()
	sheet := book.GetSheetName(0)
	if sheet == "" {
		return fail("未从上传Excel中读取到数据"), nil
	}
	rows, err := book.GetRows(sheet)
	if err != nil || len(rows) < 2 {
		return fail("未从上传Excel中读取到数据"), nil
	}
	headers := rows[0]
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	names, addresses := map[string]bool{}, map[string]bool{}
	count := 0
	for index, row := range rows[1:] {
		columns := map[string]string{}
		allEmpty := true
		for i, value := range row {
			if i >= len(headers) {
				break
			}
			value = strings.TrimSpace(value)
			columns[headers[i]] = value
			allEmpty = allEmpty && value == ""
		}
		if allEmpty {
			continue
		}
		name, ip, masterIP := columns["主机名称(必填*)"], columns["主机IP(必填*)"], columns["主节点IP(必填*)"]
		if name == "" || !hostNamePattern.MatchString(name) || len(name) > 64 || net.ParseIP(ip).To4() == nil {
			return fail(fmt.Sprintf("第%d条数据录入失败：主机名称或IP不合法！", index+1)), nil
		}
		if names[name] || addresses[ip] {
			return fail(fmt.Sprintf("第%d条数据录入失败：导入Excel包含重复主机名称或IP", index+1)), nil
		}
		names[name], addresses[ip] = true, true
		port := 5555
		if p := columns["文件端口(默认5555)"]; p != "" {
			port = num(p)
		}
		if port < 1 || port > 32767 {
			return fail(fmt.Sprintf("第%d条数据录入失败：TCP端口号不合法！", index+1)), nil
		}
		var masterID int
		var routerID sql.NullInt64
		err := tx.QueryRowContext(r.Context(), "SELECT id,router_id FROM ap_master_t WHERE app_id=$1 AND host_ip=$2 ORDER BY id LIMIT 1 FOR KEY SHARE", app(r), masterIP).Scan(&masterID, &routerID)
		if errors.Is(err, sql.ErrNoRows) {
			return fail(fmt.Sprintf("第%d条数据录入失败：未找到对应主节点", index+1)), nil
		}
		if err != nil {
			return nil, err
		}
		var exists bool
		err = tx.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE app_id=$1 AND (host_name=$2 OR host_ip=$3))", app(r), name, ip).Scan(&exists)
		if err != nil {
			return nil, err
		}
		if exists {
			return fail(fmt.Sprintf("第%d条数据录入失败：重复主机名称或IP", index+1)), nil
		}
		_, err = tx.ExecContext(r.Context(), `INSERT INTO ap_agent_t(app_id,host_name,host_ip,master_id,router_id,tcp_port,
			region,network_partition,description,created_date,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),$10)`,
			app(r), name, ip, fmt.Sprint(masterID), routerID, port, columns["区域"], columns["安全域"], columns["描述"], actor(r))
		if err != nil {
			return nil, err
		}
		count++
	}
	if count == 0 {
		return fail("未从上传Excel中读取到数据"), nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return message("上传节点完成！"), nil
}
