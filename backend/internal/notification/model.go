package notification

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/iam"
	"hiops/internal/notification/channelinput"
	"hiops/internal/outbound"
)

type Service struct {
	DB             *sql.DB
	IAM            *iam.Service
	CredentialKey  string
	Policy         func(context.Context, *sql.Tx) (outbound.OutboundPolicy, error)
	CheckSource    func(context.Context, *sql.Tx, string, string) error
	ScheduleSource func(context.Context, *sql.Tx, string, string, string) error
}

type Channel struct {
	ID               string      `json:"id" label:"渠道编号" required:"true"`
	Revision         int64       `json:"revision" label:"配置版本" required:"true"`
	Name             string      `json:"name" label:"渠道名称" required:"true"`
	Kind             string      `json:"kind" label:"渠道方式" enum:"webhook,wecom,dingtalk,feishu,smtp" required:"true"`
	Enabled          bool        `json:"enabled" label:"是否启用" required:"true"`
	Purposes         []string    `json:"purposes" label:"用途" required:"true"`
	URLHost          string      `json:"urlHost" label:"接收方主机" required:"true"`
	HasURL           bool        `json:"hasUrl" label:"已配置地址" required:"true"`
	HasSigningSecret bool        `json:"hasSigningSecret" label:"已配置签名" required:"true"`
	SMTPHost         string      `json:"smtpHost,omitempty" label:"邮件服务器主机"`
	SMTPPort         int         `json:"smtpPort,omitempty" label:"邮件服务器端口"`
	SMTPTLSMode      string      `json:"smtpTlsMode,omitempty" label:"传输加密方式" enum:"starttls,tls,none"`
	SMTPFrom         string      `json:"smtpFrom,omitempty" label:"发件人地址"`
	SMTPTo           []string    `json:"smtpTo,omitempty" label:"收件人地址"`
	SMTPUsername     string      `json:"smtpUsername,omitempty" label:"认证账号"`
	HasSMTPPassword  bool        `json:"hasSmtpPassword,omitempty" label:"已配置认证密码"`
	LastTest         *TestResult `json:"lastTest" label:"当前版本最近一次测试"`
	UpdatedAt        time.Time   `json:"updatedAt" label:"更新时间" required:"true"`
}

type Capabilities struct {
	Kinds    []string `json:"kinds" label:"方式" required:"true"`
	Purposes []string `json:"purposes" label:"用途" required:"true"`
}
type ChannelList struct {
	Capabilities Capabilities `json:"capabilities" label:"已开放能力" required:"true"`
	Items        []Channel    `json:"items" label:"通知渠道" required:"true"`
	Total        int64        `json:"total" label:"总数" required:"true"`
}

type TestAccepted struct {
	TestID string `json:"testId" label:"测试编号" required:"true"`
}
type TestResult struct {
	TestID     string     `json:"testId" label:"测试编号" required:"true"`
	ChannelID  string     `json:"channelId" label:"渠道编号" required:"true"`
	Revision   int64      `json:"revision" label:"配置版本" required:"true"`
	Status     string     `json:"status" label:"测试状态" required:"true" enum:"pending,succeeded,failed,unknown"`
	Message    string     `json:"message" label:"结果说明" required:"true"`
	RequestID  string     `json:"requestId" label:"请求编号" required:"true"`
	CreatedAt  time.Time  `json:"createdAt" label:"受理时间" required:"true"`
	FinishedAt *time.Time `json:"finishedAt,omitempty" label:"完成时间"`
}

type NotificationOption struct {
	ID                string `json:"id" label:"渠道编号" required:"true"`
	Name              string `json:"name" label:"渠道名称" required:"true"`
	Kind              string `json:"kind" label:"方式" enum:"webhook,wecom,dingtalk,feishu,smtp" required:"true"`
	Enabled           bool   `json:"enabled" label:"已启用" required:"true"`
	TestStatus        string `json:"testStatus" label:"测试状态" required:"true" enum:"untested,pending,succeeded,failed,unknown"`
	Available         bool   `json:"available" label:"可用" required:"true"`
	UnavailableCode   string `json:"unavailableCode" label:"不可用原因编号" required:"true"`
	UnavailableReason string `json:"unavailableReason" label:"不可用原因" required:"true"`
}

type NotificationOptions struct {
	Items []NotificationOption `json:"items" label:"可用渠道" required:"true"`
}

type NotificationBinding struct {
	Revision   int64    `json:"revision" label:"绑定版本" minimum:"0" required:"true"`
	ChannelIDs []string `json:"channelIds" label:"通知渠道" required:"true"`
	Events     []string `json:"events" label:"通知事件" required:"true"`
}

type BindingRequest struct {
	Revision   *int64   `json:"revision" label:"绑定版本" minimum:"0" required:"true"`
	ChannelIDs []string `json:"channelIds" label:"通知渠道" required:"true"`
	Events     []string `json:"events" label:"通知事件" required:"true"`
}

func (c Channel) state() channelinput.State {
	return channelinput.State{Enabled: c.Enabled, Kind: c.Kind, Purposes: c.Purposes, HasURL: c.HasURL}
}
