// Package proto 是平台和机器上的节点程序之间的约定。
//
// 节点程序只往外连：带着接入凭证登记一次，之后一直来问“有活吗”，领到就做，做完报结果。
package proto

// Header 是节点程序每次请求带的身份：编号.口令。
const Header = "X-Hiops-Host"

// Deleted 是平台回的错误代号：这台机器已经在平台上删掉，节点程序看到就把自己卸了。
const Deleted = "host-deleted"

// Facts 是机器的基本情况。
type Facts struct {
	OS     string   `json:"os"`
	Kernel string   `json:"kernel"`
	Arch   string   `json:"arch"`
	CPU    int      `json:"cpu"`
	Memory int64    `json:"memory"`
	Disks  []Disk   `json:"disks"`
	IPs    []string `json:"ips"`
	Root   bool     `json:"root"`
}

// Disk 是一个分区。数据常常单独放一块盘，只看系统盘会说不准。
type Disk struct {
	Path  string `json:"path"`
	Total int64  `json:"total"`
	Free  int64  `json:"free"`
}

// Join 是登记。Name、IP 是人指定的，没指定就用机器自己的 Hostname、Address。
type Join struct {
	Token    string `json:"token"`
	Before   string `json:"before,omitempty"` // 以前登记过的身份，靠它认出是原来那台
	Name     string `json:"name,omitempty"`
	IP       string `json:"ip,omitempty"`
	Hostname string `json:"hostname"`
	Address  string `json:"address"`
	Facts    Facts  `json:"facts"`
}

// Joined 是登记的结果，Secret 以后每次请求都要带。Name、IP 是平台上记的。
type Joined struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
	Env    string `json:"env"`
	Name   string `json:"name"`
	IP     string `json:"ip"`
}

// Poll 问有没有活。Known 是手上正在做的，平台据此补发丢掉的、通知要停的。
type Poll struct {
	Known []int64 `json:"known"`
	Facts Facts   `json:"facts"`
	Sum   string  `json:"sum"`             // 节点程序自己的 SHA-256，和平台的不一样就更新
	Hello bool    `json:"hello,omitempty"` // 刚启动或刚恢复连接：没活也马上回，好知道已经连上
}

// PollReply 是回答，什么都没有就是没活。
type PollReply struct {
	Task   *Task   `json:"task,omitempty"`
	Cancel []int64 `json:"cancel,omitempty"`
	Update string  `json:"update,omitempty"` // 新程序的 SHA-256
}

// 活的种类。
const (
	Prepare = "prepare" // 查端口和磁盘，下发文件
	Run     = "run"     // 执行一段命令
	HTTP    = "http"    // 等一个网页能访问
	TCP     = "tcp"     // 等一个端口能连上
	Clean   = "clean"   // 删掉下发的文件
)

// Task 是一台机器上的一件活。
type Task struct {
	ID      int64  `json:"id"`
	Attempt int    `json:"attempt"`
	Kind    string `json:"kind"`
	Install string `json:"install"` // 安装编号，每个安装在机器上有自己的目录
	Digest  string `json:"digest"`  // 安装包内容的编号，内容变了重新下发

	Files      []File            `json:"files,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Secrets    []string          `json:"secrets,omitempty"` // 写日志前要遮住的值
	Script     string            `json:"script,omitempty"`
	Target     string            `json:"target,omitempty"`
	Expect     string            `json:"expect,omitempty"`
	Wait       int               `json:"wait,omitempty"` // 没成功就隔一会儿再试，最多试这么多秒；0 只做一次
	Timeout    int               `json:"timeout"`        // 秒
	Ports      []Port            `json:"ports,omitempty"`
	PortsFatal bool              `json:"portsFatal,omitempty"` // 端口被占就算失败，否则只提醒
}

// File 是要下发的一个文件，按内容的 SHA-256 取。
type File struct {
	Path string `json:"path"`
	Sum  string `json:"sum"`
	Size int64  `json:"size"`
	Exec bool   `json:"exec,omitempty"`
}

// Port 是装之前要确认没人用的端口。
type Port struct {
	Title string `json:"title"`
	Port  int    `json:"port"`
}

// Result 是一件活的结果，Error 为空就是成功。
type Result struct {
	Error   string            `json:"error"`
	Lost    bool              `json:"lost,omitempty"` // 做到一半断了，不知道做没做成
	Outputs map[string]string `json:"outputs,omitempty"`
}
