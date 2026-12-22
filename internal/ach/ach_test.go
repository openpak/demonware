package ach

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func grpcFrame(payload []byte) []byte {
	f := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(f[1:5], uint32(len(payload)))
	copy(f[5:], payload)
	return f
}

func TestClientUpsertAndUnlock(t *testing.T) {
	const wantKey = "test-achievements-key-0123456789abcdef"
	var methods []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-internal-key") != wantKey {
			t.Errorf("bad internal key %q", r.Header.Get("x-internal-key"))
		}
		_, _ = io.ReadAll(r.Body)
		methods = append(methods, r.URL.Path)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(grpcFrame(nil))
		w.Header().Set("Grpc-Status", "0")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c, err := New(srv.URL, wantKey, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UpsertCatalogue(context.Background(), "switch", "0100F9F00C696000", "Crash Team Racing Nitro-Fueled", []CatalogueItem{
		{ID: "first_race", Name: "Start Your Engines", Description: "Finish a race.", Grade: "bronze", Position: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Unlock(context.Background(), "switch", "0100F9F00C696000", "11111111-1111-1111-1111-111111111111", []UnlockItem{
		{AchievementID: "first_race", UnlockedUnix: 1700000000, Progress: 100, Grade: "bronze"},
	}); err != nil {
		t.Fatal(err)
	}
	if len(methods) != 2 || methods[0] != "/openpak.achievements.v1.Achievements/UpsertCatalogue" || methods[1] != "/openpak.achievements.v1.Achievements/Unlock" {
		t.Fatalf("methods=%v", methods)
	}
}
