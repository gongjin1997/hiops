package cli

import (
	"fmt"
	"net"
)

// NewSubnetListenerForTest wraps a listener so only peers on subnet are accepted.
func NewSubnetListenerForTest(l net.Listener, subnet *net.IPNet) net.Listener {
	return subnetListener{Listener: l, subnet: subnet}
}

// The extra listener serves only peers on the selected interface's IPv4 subnet.
type subnetListener struct {
	net.Listener
	subnet *net.IPNet
}

func (l subnetListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		peer, ok := conn.RemoteAddr().(*net.TCPAddr)
		if ok && l.subnet.Contains(peer.IP) {
			return conn, nil
		}
		conn.Close()
	}
}

func listenLAN(host, port string) (net.Listener, error) {
	ip := net.ParseIP(host).To4()
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsLoopback() {
		return nil, fmt.Errorf("HIOPS_SERVER_LAN_IP 需要本机局域网接口的 IPv4 地址")
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		subnet, ok := addr.(*net.IPNet)
		if ok && subnet.IP.Equal(ip) {
			l, err := net.Listen("tcp4", net.JoinHostPort(ip.String(), port))
			if err != nil {
				return nil, err
			}
			return subnetListener{Listener: l, subnet: subnet}, nil
		}
	}
	return nil, fmt.Errorf("HIOPS_SERVER_LAN_IP %s 未分配给本机接口", host)
}
