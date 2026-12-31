package version

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const defaultManifest = "manifest-v2.json"
const directoryTemplate = "template.json"
const directoryParameters = "parameters.json"

// 文件始终按清单解析。目录内已有清单时，读不到、内容有误或签名失效都不再猜测。
func kitSource(root *os.Root, key string) (dir, file string, err error) {
	info, err := root.Stat(filepath.FromSlash(key))
	if err != nil {
		return "", "", httpx.Rejection("找不到交付目录或清单，请检查相对于交付源目录的路径")
	}
	if !info.IsDir() {
		return path.Dir(key), path.Base(key), nil
	}
	if _, err = root.Lstat(filepath.FromSlash(path.Join(key, defaultManifest))); err == nil {
		return key, defaultManifest, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", "", httpx.Rejection("无法读取目录内的 manifest-v2.json")
	}
	return key, "", nil
}

// 标准目录只是清单的另一种输入方式。参数和检查共用整版读取预算，直接交给清单校验。
func directoryArray[T any](root *os.Root, key, label string, remaining *int64, dest *[]T) error {
	data, err := readKitText(root, key, *remaining)
	if err != nil {
		return err
	}
	*remaining -= int64(len(data))
	if httpx.StrictJSON(bytes.NewReader(data), dest) != nil || *dest == nil {
		return httpx.Rejection(fmt.Sprintf("%s 需要填写与清单一致的%s数组", key, label))
	}
	return nil
}

// 只处理结构确定的交付包。每个目录生成一个普通服务，仍由清单校验、登记和规划决定能否执行。
func (s *Service) directoryManifest(ctx context.Context, root *os.Root, dir string) ([]byte, error) {
	product, release := path.Base(path.Dir(dir)), path.Base(dir)
	if !versionStrPattern.MatchString(product) || !versionStrPattern.MatchString(release) {
		return nil, httpx.Rejection("请填写产品编码/版本号，或直接填写清单路径")
	}
	// 标准目录已经确定产品和版本。已就绪的版本不再读包，首次并发引入仍由版本锁和唯一约束裁决。
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_product_versions
 WHERE product=$1 AND version=$2 AND `+readyVersion+`)`, product, release).Scan(&exists); err != nil {
		return nil, err
	}
	if exists {
		return nil, errVersionExists
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(entries) == 0 {
		return nil, httpx.Rejection("版本目录为空或不可读，请按服务创建子目录")
	}
	m := ManifestV2{FormatVersion: 2, Product: product, Name: product, Version: release, Artifactory: []ArtifactEntry{}}
	files := directoryFiles{root: root, remaining: maxVersionFileBytes, scripts: map[string]string{}}
	for _, entry := range entries {
		if entry.Type().IsRegular() && (entry.Name() == directoryTemplate || entry.Name() == "install.sh") {
			if files.shared != "" {
				return nil, httpx.Rejection("版本目录的 install.sh 与 template.json 只能二选一")
			}
			files.shared = entry.Name()
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == directoryParameters && entry.Type().IsRegular() {
			if err := directoryArray(root, name, "参数", &files.remaining, &m.Parameters); err != nil {
				return nil, err
			}
			continue
		}
		if name == files.shared {
			continue
		}
		if !entry.IsDir() || !versionStrPattern.MatchString(name) {
			return nil, httpx.Rejection("版本目录只放服务子目录和可选的 parameters.json、install.sh 或 template.json，服务名使用字母、数字、点、短横线和下划线。其他布局请提供 manifest-v2.json")
		}
		items, err := fs.ReadDir(root.FS(), name)
		if err != nil {
			return nil, httpx.Rejection(fmt.Sprintf("无法读取服务目录 %s", name))
		}
		if err = m.addServiceFiles(&files, name, items); err != nil {
			return nil, err
		}
	}
	if files.shared != "" && !files.used {
		return nil, httpx.Rejection("版本目录里的 " + files.shared + " 没有对应的 JAR 服务，请移除未使用的文件")
	}
	if files.shared == directoryTemplate {
		// 根目录的模板文件和同名服务目录不可能同时存在。
		m.Artifactory = append(m.Artifactory, ArtifactEntry{ID: "art-" + directoryTemplate, Type: "template", Name: directoryTemplate, Path: directoryTemplate, Version: m.Version})
	}
	// 所有目录都确定后再读取大文件，核对阶段与实际搬运均使用固定大小的缓冲。
	buf := make([]byte, artifactBufferSize)
	for i := range m.Artifactory {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a := &m.Artifactory[i]
		a.Size, a.ChecksumSHA256, err = a.transfer(ctx, root, io.Discard, buf)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(m)
}

// 共用安装定义只是源文件。生成清单时仍为每个主机服务独立声明动作和参数范围。
type directoryFiles struct {
	root      *os.Root
	shared    string
	used      bool
	remaining int64
	scripts   map[string]string
}

func (m *ManifestV2) addDirectoryScript(files *directoryFiles, name, key string) error {
	if _, seen := files.scripts[key]; !seen {
		data, err := readKitText(files.root, key, ops.MaxScriptBytes)
		if err != nil {
			return err
		}
		files.scripts[key] = store.SHA256Hex(data)
	}
	action := strings.TrimSuffix(path.Base(key), ".sh")
	m.Scripts = append(m.Scripts, ScriptEntry{Name: name + "-" + action, Service: name, Action: action, Type: "shell", Path: key, SHA256: files.scripts[key]})
	return nil
}

func (m *ManifestV2) addServiceFiles(files *directoryFiles, name string, items []fs.DirEntry) error {
	service := ServiceSpec{Name: name, App: m.Product}
	reject := func(reason string) error {
		return httpx.Rejection(fmt.Sprintf("服务 %s，%s。可整理目录或改用 manifest-v2.json", name, reason))
	}
	scripts := len(m.Scripts)
	var jar, install bool
	for _, item := range items {
		file := item.Name()
		key := path.Join(name, file)
		if !item.Type().IsRegular() || !kitPath(key) {
			return reject("只支持直接放在服务目录里的普通文件")
		}
		switch file {
		case "checks.json":
			if err := directoryArray(files.root, key, "检查项", &files.remaining, &service.Checks); err != nil {
				return err
			}
		case "init.sql":
			service.SQLFile = key
		case "rollback.sql":
			service.SQLRollbackFile = key
		case "deployment.yaml":
			service.ContainerManifest = key
		case "install.sh", "upgrade.sh", "rollback.sh", "uninstall.sh":
			if file == "install.sh" {
				install = true
			}
			if err := m.addDirectoryScript(files, name, key); err != nil {
				return err
			}
		default:
			a := ArtifactEntry{Name: file, Path: key, ServiceName: name, Version: m.Version}
			switch {
			case file == directoryTemplate:
				service.TemplateRef = name
				a.Type, a.ID = "template", "art-"+name
			case strings.HasSuffix(file, ".jar") && len(file) > len(".jar"):
				if jar {
					return reject("存在多个 JAR，请为每个服务保留一个 JAR")
				}
				jar = true
				a.Type, a.ID = "package", "jar-"+name
				service.ArtifactRefs = []string{a.ID}
			default:
				return reject("无法识别文件 " + file)
			}
			m.Artifactory = append(m.Artifactory, a)
		}
	}
	host := jar || len(m.Scripts) > scripts || service.TemplateRef != ""
	switch {
	case service.SQLFile != "":
		if host || service.ContainerManifest != "" {
			return reject("数据库和应用需要分成两个服务目录")
		}
		service.Tier, service.Connection = "M1", name
		m.Connections = append(m.Connections, ConnectionSpec{Name: name, Type: "postgres"})
	case service.SQLRollbackFile != "":
		return reject("rollback.sql 对应的 init.sql 缺失")
	case host:
		if !jar || (!install && service.TemplateRef == "" && files.shared == "") {
			return reject("主机服务需一个 JAR，并在服务目录或版本目录提供 install.sh 或 template.json")
		}
		if !install && service.TemplateRef == "" {
			files.used = true
			if files.shared == directoryTemplate {
				service.TemplateRef = directoryTemplate
			} else if err := m.addDirectoryScript(files, name, files.shared); err != nil {
				return err
			}
		}
	case service.ContainerManifest == "":
		return reject("缺少主机安装文件、deployment.yaml 或 init.sql")
	}
	m.Services = append(m.Services, service)
	return nil
}
