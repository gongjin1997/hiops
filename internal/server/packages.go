package server

import (
	"fmt"
	"net/http"

	"hiops/examples"
	"hiops/internal/core"
)

func (s *Server) packages(*call) (any, error) { return s.core.Packages() }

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

// downloadSample 下载示例包，照着改就是自己的包。
func (s *Server) downloadSample(c *call) (any, error) {
	name := c.URL.Query().Get("name")
	data, err := examples.Archive(name)
	if err != nil {
		return nil, core.Bad("没有这个示例包")
	}
	c.w.Header().Set("Content-Type", "application/gzip")
	c.w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.tar.gz"`, name))
	c.w.Header().Set("Content-Length", fmt.Sprint(data.Len()))
	c.w.WriteHeader(http.StatusOK)
	data.WriteTo(c.w)
	return sent, nil
}
