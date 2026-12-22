// Package ach is a minimal HTTP/2 gRPC client for OpenPak's neutral
// achievements service (openpak.achievements.v1.Achievements).
package ach

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const servicePrefix = "/openpak.achievements.v1.Achievements/"

// Client talks to openpak-achievements over gRPC (HTTP/2).
type Client struct {
	base    string
	key     string
	http    *http.Client
	Timeout time.Duration
}

// New builds a client for openpak-achievements (e.g. "openpak-achievements:20221"
// or "http://openpak-achievements:20221"). key is sent as x-internal-key metadata.
func New(addr, key string, hc *http.Client) (*Client, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("achievements address is required")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("achievements address must be host:port or http(s)://host:port, got %q", addr)
	}
	if key == "" {
		return nil, errors.New("achievements internal key is required")
	}
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP2(true)
		tr.Protocols.SetUnencryptedHTTP2(true)
		hc = &http.Client{Transport: tr}
	}
	return &Client{base: strings.TrimRight(addr, "/"), key: key, http: hc}, nil
}

// CatalogueItem describes one achievement definition uploaded via UpsertCatalogue.
type CatalogueItem struct {
	ID          string
	Name        string
	Description string
	Grade       string
	Position    uint32
}

// UnlockItem is one unlock or progress mark.
type UnlockItem struct {
	AchievementID string
	UnlockedUnix  int64
	Progress      uint32
	Grade         string
}

// UpsertCatalogue registers or refreshes achievement definitions for (network, title).
func (c *Client) UpsertCatalogue(ctx context.Context, network, title, titleName string, items []CatalogueItem) error {
	var req pb
	req.msg(1, encodeRef(network, title))
	req.str(2, titleName)
	for _, it := range items {
		var m pb
		m.str(1, it.ID)
		m.str(4, it.Name)
		m.str(5, it.Description)
		m.str(6, it.Grade)
		m.varint(11, uint64(it.Position))
		req.msg(4, m)
	}
	_, err := c.call(ctx, "UpsertCatalogue", req)
	return err
}

// Unlock records unlocks/progress for one account on (network, title).
func (c *Client) Unlock(ctx context.Context, network, title, account string, items []UnlockItem) error {
	if len(items) == 0 {
		return nil
	}
	var req pb
	req.msg(1, encodeRef(network, title))
	req.str(2, account)
	for _, it := range items {
		var m pb
		m.str(1, it.AchievementID)
		m.varint(2, uint64(it.UnlockedUnix))
		m.varint(3, uint64(it.Progress))
		m.str(4, it.Grade)
		req.msg(3, m)
	}
	_, err := c.call(ctx, "Unlock", req)
	return err
}

// Error is a non-OK gRPC status.
type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("achievements: grpc status %d: %s", e.Code, e.Message)
}

func (c *Client) call(ctx context.Context, method string, payload []byte) ([]byte, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	frame := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+servicePrefix+method, bytes.NewReader(frame))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("x-internal-key", c.key)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	st, msg := resp.Trailer.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Message")
	if st == "" {
		st, msg = resp.Header.Get("Grpc-Status"), resp.Header.Get("Grpc-Message")
	}
	if st == "" {
		return nil, errors.New("achievements: response without grpc-status")
	}
	code, err := strconv.Atoi(st)
	if err != nil {
		return nil, errors.New("achievements: bad grpc-status")
	}
	if code != 0 {
		return nil, &Error{Code: code, Message: msg}
	}
	if len(body) < 5 || body[0] != 0 {
		return nil, errors.New("achievements: bad message frame")
	}
	if n := binary.BigEndian.Uint32(body[1:5]); int(n) != len(body)-5 {
		return nil, errors.New("achievements: bad message length")
	}
	return body[5:], nil
}

func encodeRef(network, title string) pb {
	var r pb
	r.str(1, network)
	r.str(2, title)
	return r
}

type pb []byte

func (p *pb) str(field int, s string) {
	if s == "" {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(s)))
	*p = append(*p, s...)
}

func (p *pb) msg(field int, b []byte) {
	if len(b) == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(b)))
	*p = append(*p, b...)
}

func (p *pb) varint(field int, v uint64) {
	if v == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3)
	*p = binary.AppendUvarint(*p, v)
}
