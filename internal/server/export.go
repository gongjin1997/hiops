package server

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"hiops/internal/core"
	"hiops/internal/proto"
)

var statusText = map[string]string{core.StatusRunning: "执行中", core.StatusOK: "正常", core.StatusUnhealthy: "检查没过", core.StatusFailed: "没做完",
	statusOffline: "有机器离线", statusInstalled: "已装好"}

// export 导出一个环境的交付清单：装了什么、在哪、怎么访问，有哪些机器。密码不导出。
func (s *Server) export(c *call) (any, error) {
	envs, err1 := s.core.Envs()
	id, env := c.URL.Query().Get("env"), ""
	for _, e := range envs {
		if e.ID == id {
			env = e.Name
		}
	}
	installs, err2 := s.core.Installs(id, false)
	machines, err3 := s.core.Hosts(id)
	hosts, err4 := s.core.AllHosts()
	lib, err5 := s.library()
	settings, err6 := s.core.Settings()
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}
	zone, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		return nil, err
	}
	at := time.Now().In(zone)
	rows := [][]string{{"交付清单"}, {"现场", settings.Site}, {"环境", env}, {"导出时间", at.Format("2006-01-02 15:04")}, {},
		{"软件"}, {"名称", "软件", "版本", "状态", "机器", "访问信息", "安装人", "安装时间"}}
	for i := range installs {
		r, outputs, err := s.row(&installs[i], lib[installs[i].Package], hosts)
		if err != nil {
			return nil, err
		}
		var on, info []string
		for _, id := range installs[i].Machines() {
			on = append(on, hosts[id].Name+" "+hosts[id].IP)
		}
		for _, o := range outputs {
			if o.Secret {
				o.Value = "（密码，在平台上看）"
			}
			info = append(info, o.Title+"："+o.Value)
		}
		rows = append(rows, []string{r.Name, r.Title, r.Version, statusText[r.Status], strings.Join(on, "\n"), strings.Join(info, "\n"),
			r.CreatedBy, time.UnixMilli(r.CreatedAt).In(zone).Format("2006-01-02 15:04")})
	}
	rows = append(rows, []string{}, []string{"机器"}, []string{"主机名", "IP", "系统", "配置", "装了什么"})
	for _, h := range machines {
		used, err := s.core.InstallsOn(h.ID)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, i := range used {
			names = append(names, i.Name)
		}
		rows = append(rows, []string{h.Name, h.IP, h.Facts.OS + " " + h.Facts.Arch, configText(h.Facts), strings.Join(names, "、")})
	}
	name := "交付清单"
	for _, part := range []string{settings.Site, env, at.Format("2006-01-02")} {
		if part != "" {
			name += "-" + part
		}
	}
	c.w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	c.w.Header().Set("Content-Disposition", `attachment; filename="installs.csv"; filename*=UTF-8''`+url.PathEscape(name+".csv"))
	io.WriteString(c.w, "\ufeff") // Excel 靠它认出是 UTF-8
	w := csv.NewWriter(c.w)
	for _, row := range rows {
		for i, v := range row {
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
				row[i] = "'" + v // 免得被表格软件当公式执行
			}
		}
		w.Write(row)
	}
	w.Flush()
	return sent, nil
}

func configText(f proto.Facts) string {
	gb := func(n int64) string { return fmt.Sprintf("%.0f GB", float64(n)/(1<<30)) }
	out := fmt.Sprintf("%d 核，内存 %s", f.CPU, gb(f.Memory))
	for _, d := range f.Disks {
		out += fmt.Sprintf("，%s 分区 %s", d.Path, gb(d.Total))
	}
	return out
}
