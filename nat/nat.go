// Package nat answers the games' UDP 3074 traffic: the NAT probes that tell a console its
// public address and NAT type, and the introductions that let a joiner reach a host
// (docs/protocol.md §5). It also runs the optional per-pair UDP relay.
package nat

import (
	"encoding/binary"
	"log/slog"
	"net"
	"sync/atomic"
)

// Known decides whether an address belongs to a player connected to the lobby. Probes are
// answered for anyone (the game probes before it opens the lobby); introductions only run
// between connected players, so the server cannot be used to bounce packets elsewhere.
type Known func(ip net.IP) bool

// Server is the UDP 3074 responder. When AltConn and AltReplyConn are also configured (two
// extra UDP ports distinct from Port and from each other), NAT discovery probes can classify
// Open, Moderate and Strict NAT accurately: Probe 1 (flag 0) announces (ServerIP, AltPort) as
// the secondary server, Probe 2 (flag 3) is answered from AltReplyConn (a third port, so
// bdNATTypeDiscoveryClient sees from.IP == server2.IP && from.Port != server2.Port for Open
// NAT), and Probe 3 (flag 2) arrives on AltConn so symmetric NATs allocate a distinct mapping.
type Server struct {
	Conn         *net.UDPConn
	AltConn      *net.UDPConn // optional secondary NAT probe listener (server2)
	AltReplyConn *net.UDPConn // optional third UDP socket for Probe 2 (flag 3) replies
	ServerIP     net.IP       // announced in NAT discovery replies
	Port         int
	AltPort      int // secondary port announced as server2; 0 falls back to Port
	Known        Known
	Log          *slog.Logger

	Probes, Intros, Denied atomic.Int64
}

const introSize = 29

func (s *Server) altPort() int {
	if s.AltPort > 0 {
		return s.AltPort
	}
	return s.Port
}

// Serve reads from the primary NAT socket until it is closed.
func (s *Server) Serve() error {
	buf := make([]byte, 2048)
	for {
		n, from, err := s.Conn.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if from.IP.To4() == nil || n < 3 {
			continue
		}
		if reply := s.handle(buf[:n], from); reply != nil {
			dstConn := reply.via
			if dstConn == nil {
				dstConn = s.Conn
			}
			_, _ = dstConn.WriteToUDP(reply.data, reply.to)
		}
	}
}

// ServeAlt reads from the optional secondary NAT probe socket (AltConn) until it is closed.
func (s *Server) ServeAlt() error {
	if s.AltConn == nil {
		return nil
	}
	buf := make([]byte, 2048)
	for {
		n, from, err := s.AltConn.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if from.IP.To4() == nil || n < 3 {
			continue
		}
		if reply := s.handleAlt(buf[:n], from); reply != nil {
			_, _ = s.AltConn.WriteToUDP(reply.data, reply.to)
		}
	}
}

// DrainAltReply discards any stray packets arriving on AltReplyConn until it is closed.
func (s *Server) DrainAltReply() error {
	if s.AltReplyConn == nil {
		return nil
	}
	buf := make([]byte, 2048)
	for {
		if _, _, err := s.AltReplyConn.ReadFromUDP(buf); err != nil {
			return err
		}
	}
}

type out struct {
	data []byte
	to   *net.UDPAddr
	via  *net.UDPConn
}

func addr(ip net.IP, port int) []byte {
	return binary.LittleEndian.AppendUint16(append([]byte(nil), ip.To4()...), uint16(port))
}

func slotAddr(b []byte) *net.UDPAddr {
	ip := net.IPv4(b[0], b[1], b[2], b[3])
	port := int(binary.LittleEndian.Uint16(b[4:6]))
	if port == 0 || (b[0] == 0 && b[1] == 255 && b[2] == 0 && b[3] == 255) {
		return nil
	}
	return &net.UDPAddr{IP: ip, Port: port}
}

func (s *Server) handle(p []byte, from *net.UDPAddr) *out {
	switch {
	case p[0] == 30: // IP discovery
		s.Probes.Add(1)
		return &out{data: append([]byte{31, 2, 0}, addr(from.IP, from.Port)...), to: from}
	case p[0] == 20: // NAT discovery
		s.Probes.Add(1)
		r := append([]byte{21, 2, 0}, addr(from.IP, from.Port)...)
		r = append(r, addr(s.ServerIP, s.altPort())...)
		if len(p) >= 4 && p[3] == 3 && s.AltReplyConn != nil {
			return &out{data: r, to: from, via: s.AltReplyConn}
		}
		return &out{data: r, to: from}
	case p[0] == 0x0A && len(p) == introSize:
		dst := slotAddr(p[23:29])
		if dst == nil || dst.IP.To4() == nil || (s.Known != nil && (!s.Known(dst.IP) || !s.Known(from.IP))) {
			s.Denied.Add(1)
			return nil
		}
		s.Intros.Add(1)
		fwd := append([]byte{0x0B}, p[1:]...)
		if s.Log != nil {
			s.Log.Debug("nat: introduction")
		}
		return &out{data: fwd, to: dst}
	}
	return nil // 0x0E keepalives and anything unknown
}

func (s *Server) handleAlt(p []byte, from *net.UDPAddr) *out {
	switch {
	case p[0] == 30: // IP discovery
		s.Probes.Add(1)
		return &out{data: append([]byte{31, 2, 0}, addr(from.IP, from.Port)...), to: from, via: s.AltConn}
	case p[0] == 20: // NAT discovery Probe 3 (flag 2)
		s.Probes.Add(1)
		r := append([]byte{21, 2, 0}, addr(from.IP, from.Port)...)
		return &out{data: append(r, addr(s.ServerIP, s.altPort())...), to: from, via: s.AltConn}
	}
	return nil
}
