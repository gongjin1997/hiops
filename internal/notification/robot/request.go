// Package robot implements text-only group robot wire formats.
package robot

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	"hiops/internal/notification/channelinput"
)

func signature(key, data string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// Encode signs a fresh copy of the target and of the frozen text on each attempt.
func Encode(kind string, target *url.URL, text, secret string, at time.Time) ([]byte, error) {
	if channelinput.RobotHost(kind) == "" || channelinput.MaskWebhookURL(target.String()) != channelinput.RobotHost(kind) || text == "" || len(text) > 2000 {
		return nil, errors.New("机器人接收地址或消息无效")
	}
	if kind == channelinput.KindFeishu {
		data := map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
		if secret != "" {
			stamp := strconv.FormatInt(at.Unix(), 10)
			data["timestamp"] = stamp
			data["sign"] = signature(stamp+"\n"+secret, "")
		}
		return json.Marshal(data)
	}
	if secret != "" {
		if kind != channelinput.KindDingTalk {
			return nil, errors.New("该渠道不支持签名密钥")
		}
		stamp := strconv.FormatInt(at.UnixMilli(), 10)
		query := target.Query()
		query.Set("timestamp", stamp)
		query.Set("sign", signature(secret, stamp+"\n"+secret))
		target.RawQuery = query.Encode()
	}
	return json.Marshal(map[string]any{"msgtype": "text", "text": map[string]string{"content": text}})
}
