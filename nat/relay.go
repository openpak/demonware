package nat

import (
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/openpak/demonware/redact"
)

// Relay gives a joiner a relay address for a host it may not reach directly. The address is
// written into a free relay slot of the joiner's copy of the host's bdCommonAddr, one UDP
// port per (host, joiner) pair, and the port forwards between the host's public address and
// the joiner (docs/protocol.md §5). Off unless configured, and limited to the listed players.
type Relay struct {
	IP        net.IP
	Low, High int
	Allow     func(joiner uint64) bool
	Log       *slog.Logger

	mu    sync.Mutex
	pairs map[[2]uint64]*link
	next  int
}

type link struct {
	conn        *net.UDPConn
	port        int
	host        *net.UDPAddr
	hostLearned bool
	joinerIP    net.IP
	joiner      *net.UDPAddr
	last        time.Time
}

func copyUDPAddr(a *net.UDPAddr) *net.UDPAddr {
	if a == nil {
		return nil
	}
	cp := *a
	if a.IP != nil {
		cp.IP = append(net.IP(nil), a.IP...)
	}
	return &cp
}

const commonAddrSize = 67

// Enabled reports whether the relay has ports.
func (r *Relay) Enabled() bool { return r != nil && r.IP.To4() != nil && r.Low > 0 && r.High >= r.Low }

// CanOffer reports whether the relay is configured and allowed to inject a relay slot for
// (host, joiner) into hostAddr, without opening a UDP socket yet.
func (r *Relay) CanOffer(hostAddr []byte, host, joiner uint64) bool {
	if !r.Enabled() || len(hostAddr) < commonAddrSize || host == 0 || joiner == 0 || host == joiner ||
		(r.Allow != nil && !r.Allow(joiner)) {
		return false
	}
	if slotAddr(hostAddr[60:66]) == nil {
		return false
	}
	for slot := 1; slot <= 9; slot++ {
		if slotAddr(hostAddr[slot*6:slot*6+6]) == nil {
			return true
		}
	}
	return false
}

// Offer returns hostAddr with a relay endpoint for this joiner in its first free relay slot,
// or hostAddr unchanged when the relay is off, not allowed for the joiner, or out of ports.
func (r *Relay) Offer(hostAddr []byte, host, joiner uint64, joinerIP net.IP) []byte {
	if !r.Enabled() || len(hostAddr) < commonAddrSize || host == 0 || joiner == 0 || host == joiner ||
		(r.Allow != nil && !r.Allow(joiner)) {
		return hostAddr
	}
	public := slotAddr(hostAddr[60:66])
	if public == nil {
		return hostAddr
	}
	free := -1
	for slot := 1; slot <= 9; slot++ {
		if slotAddr(hostAddr[slot*6:slot*6+6]) == nil {
			free = slot
			break
		}
	}
	if free < 0 {
		return hostAddr
	}
	p := r.open([2]uint64{host, joiner}, public, joinerIP)
	if p == nil {
		return hostAddr
	}
	out := append([]byte(nil), hostAddr...)
	copy(out[free*6:], addr(r.IP, p.port))
	return out
}

func (r *Relay) open(key [2]uint64, host *net.UDPAddr, joinerIP net.IP) *link {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pairs == nil {
		r.pairs = map[[2]uint64]*link{}
		r.next = r.Low
		go r.sweep()
	}
	if p := r.pairs[key]; p != nil {
		if !p.hostLearned || !p.host.IP.Equal(host.IP) {
			p.host = copyUDPAddr(host)
			p.hostLearned = false
		}
		p.joinerIP, p.last = joinerIP, time.Now()
		return p
	}
	used := map[int]bool{}
	for _, p := range r.pairs {
		used[p.port] = true
	}
	for range r.High - r.Low + 1 {
		port := r.next
		if r.next++; r.next > r.High {
			r.next = r.Low
		}
		if used[port] {
			continue
		}
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
		if err != nil {
			continue
		}
		p := &link{conn: c, port: port, host: copyUDPAddr(host), joinerIP: joinerIP, last: time.Now()}
		r.pairs[key] = p
		go r.forward(p)
		r.Log.Info("relay: pair opened", "host", redact.Tag(key[0]), "joiner", redact.Tag(key[1]), "port", port)
		return p
	}
	r.Log.Warn("relay: no free port", "host", redact.Tag(key[0]), "joiner", redact.Tag(key[1]))
	return nil
}

// forward moves packets between the host and the joiner. Both peers' actual relay UDP source
// ports are learned from observed packets matching their expected IPs so symmetric-NAT hosts
// (whose relay mapping differs from their STUN port) are not dropped.
func (r *Relay) forward(p *link) {
	buf := make([]byte, 2048)
	for {
		n, from, err := p.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		r.mu.Lock()
		to := r.routeLocked(p, from)
		if to != nil {
			p.last = time.Now()
		}
		r.mu.Unlock()
		if to != nil {
			_, _ = p.conn.WriteToUDP(buf[:n], to)
		}
	}
}

func (r *Relay) routeLocked(p *link, from *net.UDPAddr) *net.UDPAddr {
	if from == nil || from.IP == nil || p.host == nil || p.host.IP == nil {
		return nil
	}
	sameIP := p.joinerIP != nil && p.host.IP.Equal(p.joinerIP)
	if sameIP {
		if !from.IP.Equal(p.host.IP) {
			return nil
		}
		switch {
		case from.Port == p.host.Port:
			p.hostLearned = true
			return copyUDPAddr(p.joiner)
		case p.joiner != nil && from.Port == p.joiner.Port:
			return copyUDPAddr(p.host)
		case p.joiner == nil:
			p.joiner = copyUDPAddr(from)
			return copyUDPAddr(p.host)
		default:
			// Joiner is already bound to a distinct port on this IP; a packet from another
			// port on the host's IP is the symmetric-NAT host's observed relay port.
			p.host = copyUDPAddr(from)
			p.hostLearned = true
			return copyUDPAddr(p.joiner)
		}
	}
	switch {
	case from.IP.Equal(p.host.IP):
		p.host = copyUDPAddr(from)
		p.hostLearned = true
		return copyUDPAddr(p.joiner)
	case p.joinerIP != nil && from.IP.Equal(p.joinerIP):
		p.joiner = copyUDPAddr(from)
		return copyUDPAddr(p.host)
	}
	return nil
}

func (r *Relay) sweep() {
	for range time.Tick(30 * time.Second) {
		r.mu.Lock()
		for k, p := range r.pairs {
			if time.Since(p.last) > 2*time.Minute {
				p.conn.Close()
				delete(r.pairs, k)
			}
		}
		r.mu.Unlock()
	}
}
