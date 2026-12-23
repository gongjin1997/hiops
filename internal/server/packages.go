package server

import (
	"fmt"
	"log"
	"net/http"

	"hiops/examples"
	"hiops/internal/core"
	"hiops/internal/pack"
)

// packages 列出安装包。密码的默认值不给，只让页面知道有。
func (s *Server) packages(*call) (any, error) {
	all, err := s.core.Packages()
	for _, p := range all {
		for i, param := range p.Spec.Params {
			if param.Type == pack.TypePassword && param.Default != nil {
				p.Spec.Params[i].Default = new(pack.Text)
			}
		}
	}
	return all, err
}

// upload 收一个安装包，请求体就是压缩包本身，边收边写磁盘。
func (s *Server) upload(c *call) (any, error) {
	p, err := s.core.Upload(c.Body, c.user.Username, c.URL.Query().Get("replace") == "1")
	return s.added(c, p, err)
}

func (s *Server) added(c *call, p *core.Package, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "加安装包", p.Spec.Title, p.Version)
	return p, nil
}

func (s *Server) deletePackage(c *call) (any, error) {
	p, err := s.core.DeletePackage(c.PathValue("name"), c.PathValue("version"))
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "删安装包", p.Spec.Title, p.Version)
	return nil, nil
}

func (s *Server) incoming(*call) (any, error) { return s.core.Incomings() }

func (s *Server) importIncoming(c *call) (any, error) {
	var in struct {
		Name    string
		Replace bool
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	p, err := s.core.Import(in.Name, c.user.Username, in.Replace)
	return s.added(c, p, err)
}

// addSample 把自带的示例包收进库里，没有安装包时也能先走一遍。
func (s *Server) addSample(c *call) (any, error) {
	for _, name := range examples.Names {
		data, err := examples.Archive(name)
		if err != nil {
			return nil, err
		}
		p, err := s.core.Upload(data, c.user.Username, true)
		if _, err := s.added(c, p, err); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// downloadPackage 把库里的一个包打回 tar.gz：拿到另一个现场用，或者照着改出自己的包。
func (s *Server) downloadPackage(c *call) (any, error) {
	p, err := s.core.Package(c.PathValue("name"), c.PathValue("version"))
	if err != nil {
		return nil, err
	}
	files := make([]pack.Entry, len(p.Files))
	for i, f := range p.Files {
		files[i] = pack.Entry{Path: f.Path, Size: f.Size, Exec: f.Exec}
	}
	c.w.Header().Set("Content-Type", "application/gzip")
	c.w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.tar.gz"`, p.Name, p.Version))
	if err := pack.WriteFiles(c.w, files, func(i int) string { file, _ := s.core.Blob(p.Files[i].Sum); return file }); err != nil {
		if c.Context().Err() == nil {
			log.Printf("下载 %s %s 没成功：%v", p.Name, p.Version, err)
		}
		panic(http.ErrAbortHandler)
	}
	return sent, nil
}
