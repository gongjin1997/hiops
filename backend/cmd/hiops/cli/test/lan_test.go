package cli_test

import (
	"net"
	"testing"
	"time"

	"hiops/cmd/hiops/cli"
)

func TestLANAcceptsOnlyOnLinkPeers(t *testing.T) {
	loopback := net.IPv4(127, 0, 0, 1)
	raw, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := raw.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	listener := cli.NewSubnetListener(raw, &net.IPNet{IP: loopback, Mask: net.CIDRMask(32, 32)})
	for _, ip := range []net.IP{net.IPv4(127, 0, 0, 2), loopback} {
		conn, err := net.DialTCP("tcp4", &net.TCPAddr{IP: ip}, raw.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if !accepted.RemoteAddr().(*net.TCPAddr).IP.Equal(loopback) {
		t.Fatalf("accepted off-link peer %v", accepted.RemoteAddr())
	}
}
