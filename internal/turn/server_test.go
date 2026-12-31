package turn

import (
	"net"
	"strconv"
	"testing"

	"github.com/pion/turn/v5"
)

func TestPort(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv("TURN_PORT", "")
		port, err := Port()
		if err != nil || port != defaultPort {
			t.Fatalf("Port() = %d, %v", port, err)
		}
	})
	t.Run("configured", func(t *testing.T) {
		t.Setenv("TURN_PORT", "5349")
		port, err := Port()
		if err != nil || port != 5349 {
			t.Fatalf("Port() = %d, %v", port, err)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		t.Setenv("TURN_PORT", "invalid")
		if _, err := Port(); err == nil {
			t.Fatal("Port() succeeded with an invalid value")
		}
	})
	t.Run("zero", func(t *testing.T) {
		t.Setenv("TURN_PORT", "0")
		if _, err := Port(); err == nil {
			t.Fatal("Port() succeeded with port zero")
		}
	})
}

func TestStartReturnsGeneratedSecret(t *testing.T) {
	listener, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	listener.Close()

	t.Setenv("TURN_PORT", strconv.Itoa(port))
	t.Setenv("TURN_SECRET", "")
	t.Setenv("TURN_PUBLIC_IP", "127.0.0.1")

	server, secret, err := Start("discard")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if secret == "" {
		t.Fatal("Start() returned an empty generated secret")
	}
}

func TestRelayAddressFollowsTailscaleForNewAllocations(t *testing.T) {
	t.Setenv("TURN_PUBLIC_IP", "")
	lan := net.ParseIP("172.18.0.2")
	var detected net.IP
	g := newRelayGenerator(func() net.IP { return detected })
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	allocate := func(want net.IP) *net.UDPAddr {
		t.Helper()
		conn, addr, err := g.AllocatePacketConn(turn.AllocateListenerConfig{Network: "udp4"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		udp := addr.(*net.UDPAddr)
		if !udp.IP.Equal(want) {
			t.Fatalf("advertised %s, want %s", udp.IP, want)
		}
		return udp
	}

	// No interfaces are usable at startup. The server still validates and
	// later recovers without ever advertising a wildcard address.
	if conn, _, err := g.AllocatePacketConn(turn.AllocateListenerConfig{Network: "udp4"}); err == nil {
		conn.Close()
		t.Fatal("allocated without a reachable interface")
	}
	detected = lan
	before := allocate(lan)
	tail := net.ParseIP("100.100.1.1")
	detected = tail
	first := allocate(tail)
	detected = lan // Tailscale temporarily offline
	allocate(lan)
	detected = net.ParseIP("100.100.1.2")
	allocate(detected)
	if !before.IP.Equal(lan) || !first.IP.Equal(tail) {
		t.Fatal("a later allocation changed an earlier relay address")
	}
}

func TestRelayAddressOverrideStaysFixed(t *testing.T) {
	t.Setenv("TURN_PUBLIC_IP", "127.0.0.1")
	g := newRelayGenerator(func() net.IP {
		t.Fatal("explicit configuration must bypass interface detection")
		return nil
	})
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	conn, addr, err := g.AllocatePacketConn(turn.AllocateListenerConfig{Network: "udp4"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if !addr.(*net.UDPAddr).IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("unexpected configured relay address %s", addr)
	}
}
