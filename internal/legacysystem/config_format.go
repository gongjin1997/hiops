package legacysystem

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

func configProperties(name, source string) (map[string]string, error) {
	out := map[string]string{}
	if strings.HasSuffix(name, ".properties") {
		return parseProperties(source)
	}
	if !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
		return nil, errors.New("配置文件扩展名必须是 properties、yml 或 yaml")
	}
	decoder := yaml.NewDecoder(strings.NewReader(source))
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, errors.New("YAML 配置格式无效")
		}
		for key, v := range doc {
			if err := flattenConfig(out, key, v, 0); err != nil {
				return nil, err
			}
		}
	}
}
func flattenConfig(out map[string]string, key string, v any, depth int) error {
	if depth > 64 {
		return errors.New("配置嵌套层级过深")
	}
	switch data := v.(type) {
	case map[string]any:
		for k, item := range data {
			if err := flattenConfig(out, key+"."+k, item, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range data {
			if err := flattenConfig(out, fmt.Sprintf("%s[%d]", key, i), item, depth+1); err != nil {
				return err
			}
		}
	case nil:
		out[key] = ""
	case map[any]any:
		return errors.New("YAML 配置键须为文本")
	default:
		out[key] = fmt.Sprint(data)
	}
	return nil
}
func escapedProperty(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		i++
		if i >= len(value) {
			break
		}
		switch value[i] {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case 'f':
			out.WriteByte('\f')
		case 'u':
			if i+4 >= len(value) {
				return "", errors.New("properties 的 Unicode 转义不完整")
			}
			n, err := strconv.ParseUint(value[i+1:i+5], 16, 16)
			if err != nil {
				return "", errors.New("properties 的 Unicode 转义无效")
			}
			i += 4
			r := rune(n)
			if utf16.IsSurrogate(r) && i+6 < len(value) && value[i+1:i+3] == "\\u" {
				m, e := strconv.ParseUint(value[i+3:i+7], 16, 16)
				if e == nil {
					pair := utf16.DecodeRune(r, rune(m))
					if pair != '�' {
						i += 6
						r = pair
					}
				}
			}
			out.WriteRune(r)
		default:
			out.WriteByte(value[i])
		}
	}
	return out.String(), nil
}
func parseProperties(source string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimLeft(lines[i], " \t\f")
		if line == "" || line[0] == '!' || line[0] == '#' {
			continue
		}
		for i+1 < len(lines) {
			backslashes := len(line) - len(strings.TrimRight(line, "\\"))
			if backslashes%2 == 0 {
				break
			}
			i++
			line = line[:len(line)-1] + strings.TrimLeft(lines[i], " \t\f")
		}
		split := len(line)
		escaped := false
		for j := 0; j < len(line); j++ {
			c := line[j]
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if strings.ContainsRune("=:\t\f ", rune(c)) {
				split = j
				break
			}
		}
		key, err := escapedProperty(line[:split])
		if err != nil {
			return nil, err
		}
		value := strings.TrimLeft(line[split:], " \t\f")
		if len(value) > 0 && (value[0] == '=' || value[0] == ':') {
			value = value[1:]
		}
		out[key], err = escapedProperty(strings.TrimLeft(value, " \t\f"))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
