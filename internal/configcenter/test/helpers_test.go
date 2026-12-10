package configcenter_test

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"hiops/internal/configcenter"
)

const (
	Prefix                     = configcenter.Prefix
	Schema                     = configcenter.SplitSchema
	ManagerPrefix              = configcenter.ManagerPrefix
	MetadataPrefix             = configcenter.MetadataPrefix
	MonitorPath                = configcenter.MonitorPath
	DeploymentConfigUpdatePath = configcenter.DeploymentConfigUpdatePath
	encryptedPrefix            = configcenter.EncryptedPrefix
	configCompatibilityLock    = configcenter.ConfigCompatibilityLock
)

var (
	Register                 = configcenter.Register
	IsRead                   = configcenter.IsRead
	UpdateDeploymentConfigs  = configcenter.UpdateDeploymentConfigs
	TryLockDeploymentConfigs = configcenter.TryLockDeploymentConfigs
	lockConfigCenterWrites   = configcenter.LockConfigCenterWrites
	encryptPassword          = configcenter.EncryptPassword
	decryptPassword          = configcenter.DecryptPassword
	get                      = configcenter.GetDocument
	insert                   = configcenter.InsertDocument
	labels                   = configcenter.LabelsCollection
	configs                  = configcenter.ConfigsCollection
	groups                   = configcenter.GroupsCollection
	views                    = configcenter.ViewsCollection
	metadata                 = configcenter.MetadataCollection
)

type (
	Options                   = configcenter.Options
	DeploymentConfigRejection = configcenter.DeploymentConfigRejection
	document                  = configcenter.Document
	dbRunner                  = configcenter.DBRunner
)

func compact(item any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(item); err != nil {
		return []byte("null")
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
}

func decodeDocument(raw []byte) (document, error) {
	var doc document
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&doc)
	return doc, err
}

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		return string(compact(v))
	}
}

func array(value any) []any {
	if arr, ok := value.([]any); ok {
		return arr
	}
	if s, ok := value.(string); ok {
		var arr []any
		decoder := json.NewDecoder(strings.NewReader(s))
		decoder.UseNumber()
		if decoder.Decode(&arr) == nil {
			return arr
		}
	}
	return nil
}

func object(value any) document {
	if obj, ok := value.(map[string]any); ok {
		return obj
	}
	if s, ok := value.(string); ok {
		obj, err := decodeDocument([]byte(s))
		if err == nil {
			return obj
		}
	}
	return nil
}
