package nat

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"net"
	"testing"
	"time"
)

func TestProbes(t *testing.T) {
	s := &Server{ServerIP: net.IPv4(203, 0, 113, 1), Port: 3074}
	from := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 7), Port: 3074}
	out := s.handle([]byte{0x1e, 0x03, 0x00}, from)
	if out == nil || !bytes.Equal(out.data, []byte{31, 2, 0, 198, 51, 100, 7, 0x02, 0x0c}) {
		t.Fatalf("IP discovery %v", out)
	}
	out = s.handle([]byte{0x14, 0x02, 0x00, 0x03}, from)
	want := []byte{21, 2, 0, 198, 51, 100, 7, 0x02, 0x0c, 203, 0, 113, 1, 0x02, 0x0c}
	if out == nil || !bytes.Equal(out.data, want) || out.to != from {
		t.Fatalf("NAT discovery %x", out.data)
	}
	if s.handle([]byte{0x0e, 0x02, 0x00}, from) != nil {
		t.Fatal("keepalive answered")
	}
}

func TestMultiPortNATDiscovery(t *testing.T) {
	loop := net.IPv4(127, 0, 0, 1)
	primary, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	alt, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	if err != nil {
		t.Fatal(err)
	}
	defer alt.Close()
	altReply, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	if err != nil {
		t.Fatal(err)
	}
	defer altReply.Close()

	p0 := primary.LocalAddr().(*net.UDPAddr).Port
	p1 := alt.LocalAddr().(*net.UDPAddr).Port
	p2 := altReply.LocalAddr().(*net.UDPAddr).Port

	srv := &Server{
		Conn:         primary,
		AltConn:      alt,
		AltReplyConn: altReply,
		ServerIP:     loop,
		Port:         p0,
		AltPort:      p1,
		Log:          slog.New(slog.DiscardHandler),
	}
	go srv.Serve()
	go srv.ServeAlt()
	go srv.DrainAltReply()

	client, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)

	// Probe 1 (flag 0) to primary -> reply from primary announces server2 = (loop, p1).
	if _, err := client.WriteToUDP([]byte{0x14, 0x02, 0x00, 0x00}, &net.UDPAddr{IP: loop, Port: p0}); err != nil {
		t.Fatal(err)
	}
	n, from, err := client.ReadFromUDP(buf)
	if err != nil || n != 15 || from.Port != p0 {
		t.Fatalf("probe 1 reply: n=%d from=%v err=%v", n, from, err)
	}
	server2 := slotAddr(buf[9:15])
	if server2 == nil || !server2.IP.Equal(loop) || server2.Port != p1 {
		t.Fatalf("probe 1 server2 = %v, want %v:%d", server2, loop, p1)
	}
	mapped1 := slotAddr(buf[3:9])
	if mapped1 == nil || mapped1.Port != client.LocalAddr().(*net.UDPAddr).Port {
		t.Fatalf("probe 1 mapped1 = %v", mapped1)
	}

	// Probe 2 (flag 3) to primary -> reply comes from altReply (p2 != p1, same IP as server2).
	// bdNATTypeDiscoveryClient classifies this as BD_NAT_OPEN (1).
	if _, err := client.WriteToUDP([]byte{0x14, 0x02, 0x00, 0x03}, &net.UDPAddr{IP: loop, Port: p0}); err != nil {
		t.Fatal(err)
	}
	n, from, err = client.ReadFromUDP(buf)
	if err != nil || n != 15 {
		t.Fatalf("probe 2 reply: n=%d err=%v", n, err)
	}
	if !from.IP.Equal(server2.IP) || from.Port != p2 || from.Port == server2.Port || from.Port == p0 {
		t.Fatalf("probe 2 from = %v, want %v:%d (distinct from p0=%d and server2=%d)", from, loop, p2, p0, p1)
	}

	// Probe 3 (flag 2) to server2 (p1) -> reply comes from p1 with mapped2.
	if _, err := client.WriteToUDP([]byte{0x14, 0x02, 0x00, 0x02}, server2); err != nil {
		t.Fatal(err)
	}
	n, from, err = client.ReadFromUDP(buf)
	if err != nil || n != 15 || from.Port != p1 {
		t.Fatalf("probe 3 reply: n=%d from=%v err=%v", n, from, err)
	}
	mapped2 := slotAddr(buf[3:9])
	if mapped2 == nil || mapped2.Port != mapped1.Port {
		t.Fatalf("probe 3 mapped2 = %v, want same port %d", mapped2, mapped1.Port)
	}
}

func intro(src, dst *net.UDPAddr) []byte {
	p := []byte{0x0A, 2, 0}
	p = append(p, bytes.Repeat([]byte{0x11}, 10)...) // id
	p = append(p, 1, 2, 3, 4)                        // hmac
	p = binary.LittleEndian.AppendUint16(append(p, src.IP.To4()...), uint16(src.Port))
	return binary.LittleEndian.AppendUint16(append(p, dst.IP.To4()...), uint16(dst.Port))
}

func TestIntroductions(t *testing.T) {
	joiner := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 7), Port: 3074}
	host := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 8), Port: 50000}
	stranger := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 80}
	known := map[string]bool{joiner.IP.String(): true, host.IP.String(): true}
	s := &Server{Known: func(ip net.IP) bool { return known[ip.String()] }, Log: slog.New(slog.DiscardHandler)}

	p := intro(joiner, host)
	out := s.handle(p, joiner)
	if out == nil || out.to.String() != host.String() || out.data[0] != 0x0B || !bytes.Equal(out.data[1:], p[1:]) {
		t.Fatalf("introduction %v", out)
	}
	if s.handle(intro(joiner, stranger), joiner) != nil {
		t.Fatal("introduced to an address that is not a player")
	}
	if s.handle(intro(stranger, host), stranger) != nil {
		t.Fatal("a non-player got an introduction")
	}
	empty := &net.UDPAddr{IP: net.IPv4(0, 255, 0, 255), Port: 0}
	if s.handle(intro(joiner, empty), joiner) != nil {
		t.Fatal("introduced to the empty slot")
	}
}

func TestRelayOffer(t *testing.T) {
	addr := make([]byte, 67)
	for slot := 1; slot <= 9; slot++ {
		copy(addr[slot*6:], []byte{0, 255, 0, 255, 0, 0})
	}
	copy(addr[60:], []byte{198, 51, 100, 8, 0x50, 0xC3}) // public 198.51.100.8:50000

	var off *Relay
	if got := off.Offer(addr, 1, 2, nil); !bytes.Equal(got, addr) {
		t.Fatal("a nil relay changed the address")
	}
	r := &Relay{IP: net.IPv4(203, 0, 113, 1), Low: 0, High: 0, Log: slog.New(slog.DiscardHandler)}
	if got := r.Offer(addr, 1, 2, nil); !bytes.Equal(got, addr) {
		t.Fatal("a relay with no ports changed the address")
	}

	// Find two free UDP ports for the test.
	c, _ := net.ListenUDP("udp4", &net.UDPAddr{})
	port := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()
	r = &Relay{IP: net.IPv4(127, 0, 0, 1), Low: port, High: port, Log: slog.New(slog.DiscardHandler),
		Allow: func(id uint64) bool { return id == 2 }}
	if got := r.Offer(addr, 1, 3, nil); !bytes.Equal(got, addr) {
		t.Fatal("relay offered to a player not listed")
	}
	got := r.Offer(addr, 1, 2, net.IPv4(127, 0, 0, 1))
	if bytes.Equal(got, addr) {
		t.Fatal("no relay offered")
	}
	if !bytes.Equal(got[6:12], binary.LittleEndian.AppendUint16([]byte{127, 0, 0, 1}, uint16(port))) {
		t.Fatalf("relay slot % x", got[6:12])
	}
	if !bytes.Equal(got[12:], addr[12:]) || !bytes.Equal(got[:6], addr[:6]) {
		t.Fatal("other slots changed")
	}
	if !bytes.Equal(addr[6:12], []byte{0, 255, 0, 255, 0, 0}) {
		t.Fatal("the host's own copy was modified")
	}
}

func TestRelayForwards(t *testing.T) {
	loop := net.IPv4(127, 0, 0, 1)
	host, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	joiner, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	defer host.Close()
	defer joiner.Close()
	host.SetReadDeadline(time.Now().Add(3 * time.Second))
	joiner.SetReadDeadline(time.Now().Add(3 * time.Second))
	c, _ := net.ListenUDP("udp4", &net.UDPAddr{})
	port := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()

	addr := make([]byte, 67)
	for slot := 1; slot <= 9; slot++ {
		copy(addr[slot*6:], []byte{0, 255, 0, 255, 0, 0})
	}
	hp := host.LocalAddr().(*net.UDPAddr).Port
	copy(addr[60:], binary.LittleEndian.AppendUint16([]byte{127, 0, 0, 1}, uint16(hp)))
	r := &Relay{IP: loop, Low: port, High: port, Log: slog.New(slog.DiscardHandler)}
	offered := r.Offer(addr, 1, 2, loop)
	relayAddr := &net.UDPAddr{IP: loop, Port: int(binary.LittleEndian.Uint16(offered[10:12]))}

	buf := make([]byte, 64)
	joiner.WriteToUDP([]byte("ping"), relayAddr)
	n, from, err := host.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "ping" || from.Port != relayAddr.Port {
		t.Fatalf("host got %q from %v (%v)", buf[:n], from, err)
	}
	host.WriteToUDP([]byte("pong"), from)
	n, _, err = joiner.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "pong" {
		t.Fatalf("joiner got %q (%v)", buf[:n], err)
	}
}

func TestRelayLearnsSymmetricNATHostPort(t *testing.T) {
	// 1. Multi-IP routing: symmetric-NAT host speaks from a different port than its STUN port.
	r := &Relay{Log: slog.New(slog.DiscardHandler)}
	stunHost := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 8), Port: 50000}
	symHost1 := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 8), Port: 55111}
	symHost2 := &net.UDPAddr{IP: net.IPv4(198, 51, 100, 8), Port: 55222}
	joinerAddr := &net.UDPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 60001}
	stranger := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 99), Port: 12345}

	p := &link{host: copyUDPAddr(stunHost), joinerIP: joinerAddr.IP}

	// Joiner speaks first: forwarded to STUN port initially.
	if to := r.routeLocked(p, joinerAddr); to == nil || to.String() != stunHost.String() {
		t.Fatalf("initial joiner route = %v, want %v", to, stunHost)
	}
	// Symmetric-NAT host replies from a different UDP port (55111 != 50000): must be learned and forwarded.
	if to := r.routeLocked(p, symHost1); to == nil || to.String() != joinerAddr.String() {
		t.Fatalf("symHost1 route = %v, want %v", to, joinerAddr)
	}
	if !p.hostLearned || p.host.Port != symHost1.Port {
		t.Fatalf("host port not learned: learned=%v addr=%v", p.hostLearned, p.host)
	}
	// Subsequent joiner packets must go to the learned symmetric-NAT port, not the stale STUN port.
	if to := r.routeLocked(p, joinerAddr); to == nil || to.String() != symHost1.String() {
		t.Fatalf("joiner after host learn = %v, want %v", to, symHost1)
	}
	// Host NAT rebind updates the learned port.
	if to := r.routeLocked(p, symHost2); to == nil || to.String() != joinerAddr.String() {
		t.Fatalf("symHost2 rebind route = %v, want %v", to, joinerAddr)
	}
	if to := r.routeLocked(p, joinerAddr); to == nil || to.String() != symHost2.String() {
		t.Fatalf("joiner after host rebind = %v, want %v", to, symHost2)
	}
	// Stranger IP is dropped without disturbing learned addresses.
	if to := r.routeLocked(p, stranger); to != nil {
		t.Fatalf("stranger routed to %v, want nil", to)
	}
	if p.host.Port != symHost2.Port || p.joiner.Port != joinerAddr.Port {
		t.Fatalf("stranger mutated link state: host=%v joiner=%v", p.host, p.joiner)
	}

	// 2. End-to-end UDP loopback test where the host's actual relay socket port differs from its STUN port.
	loop := net.IPv4(127, 0, 0, 1)
	stunSock, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	symHostSock, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	joinerSock, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: loop})
	defer stunSock.Close()
	defer symHostSock.Close()
	defer joinerSock.Close()
	symHostSock.SetReadDeadline(time.Now().Add(3 * time.Second))
	joinerSock.SetReadDeadline(time.Now().Add(3 * time.Second))

	c, _ := net.ListenUDP("udp4", &net.UDPAddr{})
	port := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()

	addr := make([]byte, 67)
	for slot := 1; slot <= 9; slot++ {
		copy(addr[slot*6:], []byte{0, 255, 0, 255, 0, 0})
	}
	stunPort := stunSock.LocalAddr().(*net.UDPAddr).Port
	copy(addr[60:], binary.LittleEndian.AppendUint16([]byte{127, 0, 0, 1}, uint16(stunPort)))
	live := &Relay{IP: loop, Low: port, High: port, Log: slog.New(slog.DiscardHandler)}
	offered := live.Offer(addr, 10, 20, loop)
	relayAddr := &net.UDPAddr{IP: loop, Port: int(binary.LittleEndian.Uint16(offered[10:12]))}

	stunSock.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	// Joiner binds its port on the relay; initial packet is forwarded to the advertised STUN port.
	_, _ = joinerSock.WriteToUDP([]byte("init"), relayAddr)
	n, _, err := stunSock.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "init" {
		t.Fatalf("stunSock got %q (%v), want init", buf[:n], err)
	}
	// Host sends from symHostSock (different port than stunPort) -> relay learns it and delivers to joiner.
	_, _ = symHostSock.WriteToUDP([]byte("from-sym-host"), relayAddr)
	n, _, err = joinerSock.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "from-sym-host" {
		t.Fatalf("joiner got %q (%v), want from-sym-host", buf[:n], err)
	}
	// Joiner replies -> relay forwards to symHostSock (learned port), not stunSock.
	_, _ = joinerSock.WriteToUDP([]byte("to-sym-host"), relayAddr)
	n, _, err = symHostSock.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "to-sym-host" {
		t.Fatalf("symHost got %q (%v), want to-sym-host", buf[:n], err)
	}
}
