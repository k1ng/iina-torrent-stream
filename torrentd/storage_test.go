package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// Stream distinct bytes through the same HTTP handler mpv uses. The last
// episode exceeds the whole cache, then a backward seek needs evicted data.
func TestCacheStreamsAcrossEviction(t *testing.T) {
	source := t.TempDir()
	series := filepath.Join(source, "series")
	if err := os.Mkdir(series, 0700); err != nil {
		t.Fatal(err)
	}
	sizes := []int{1 << 20, 1 << 20, 5 << 20, 512}
	names := []string{"01.mkv", "02.mkv", "03.mkv", "04.srt"}
	data := make([][]byte, len(sizes))
	for i, n := range sizes {
		data[i] = make([]byte, n)
		if _, err := rand.Read(data[i]); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(series, names[i]), data[i], 0600); err != nil {
			t.Fatal(err)
		}
	}
	seed := httptest.NewServer(http.FileServer(http.Dir(source)))
	defer seed.Close()
	private := true
	info := metainfo.Info{PieceLength: 64 << 10, Private: &private}
	if err := info.BuildFromFilePath(series); err != nil {
		t.Fatal(err)
	}
	raw, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: raw, UrlList: metainfo.UrlList{seed.URL + "/"}}
	var encoded bytes.Buffer
	if err := mi.Write(&encoded); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, "synthetic.torrent")
	if err := os.WriteFile(path, encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t)
	e.storage.limit = 2 << 20
	e.readahead = 128 << 10
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mt, err := e.Add(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	ih := mt.t.Load().InfoHash().HexString()
	for _, idx := range []int{0, 1, 2, 0} {
		resp := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
		e.Stream(resp, req, ih, idx)
		if resp.Code != 200 || !bytes.Equal(resp.Body.Bytes(), data[idx]) {
			t.Fatalf("episode %d: status %d, got %d of %d bytes", idx, resp.Code, resp.Body.Len(), len(data[idx]))
		}
		e.storage.mu.Lock()
		used := e.storage.used
		e.storage.mu.Unlock()
		if used > 2<<20 {
			t.Fatalf("cache over quota: %d", used)
		}
		files, err := os.ReadDir(e.cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		var diskBytes int64
		for _, entry := range files {
			fi, err := entry.Info()
			if os.IsNotExist(err) {
				continue
			} // a warm reader can evict concurrently
			if err != nil {
				t.Fatal(err)
			}
			diskBytes += fi.Size()
		}
		if diskBytes > 2<<20 {
			t.Fatalf("piece files over quota: %d", diskBytes)
		}
		if idx == 2 {
			key := pieceKey{mt.t.Load().InfoHash(), 0}
			e.storage.mu.Lock()
			old := e.storage.entries[key]
			e.storage.mu.Unlock()
			if old != nil {
				t.Fatal("first episode survived eviction")
			}
		}
	}
	sub, err := e.Prewarm(ctx, ih, 3)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(sub)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(got, data[3]) {
		t.Fatal("subtitle content mismatch")
	}
}

// A failed reserve check must stop the daemon before creating a piece file.
func TestCacheRefusesWriteBelowReserve(t *testing.T) {
	c := newStreamStorage(t.TempDir())
	low := errors.New("low disk space")
	c.checkSpace = func(string) error { return low }
	lc := newLifecycle(time.Second)
	c.onWriteFailure = func(error) { lc.trigger() }
	p := cachedPiece{cache: c, size: 8192}
	n, err := p.WriteAt([]byte{1}, 0)
	if n != 0 || !errors.Is(err, low) {
		t.Fatalf("write: %d, %v", n, err)
	}
	select {
	case <-lc.shutdown:
	default:
		t.Fatal("shutdown was not requested")
	}
	files, err := os.ReadDir(c.dir)
	if err != nil || len(files) != 0 || c.used != 0 {
		t.Fatalf("unexpected cache after refusal: %v, %v", files, err)
	}
}

func TestCacheSharesBudgetAcrossTorrents(t *testing.T) {
	c := newStreamStorage(t.TempDir())
	c.limit = 8192
	write := func(p cachedPiece, verified bool) {
		t.Helper()
		if _, err := p.WriteAt(make([]byte, p.size), 0); err != nil {
			t.Fatal(err)
		}
		if verified {
			if err := p.MarkComplete(); err != nil {
				t.Fatal(err)
			}
		}
	}
	a := cachedPiece{c, pieceKey{hash: metainfo.Hash{1}}, 4096}
	b := cachedPiece{c, pieceKey{hash: metainfo.Hash{2}}, 4096}
	d := cachedPiece{c, pieceKey{hash: metainfo.Hash{3}}, 4096}
	write(a, true)
	write(b, true)
	if _, err := a.readAt(make([]byte, 1), 0, true); err != nil {
		t.Fatal(err)
	}
	write(d, false)
	if !a.Completion().Complete || b.Completion().Complete || d.Completion().Complete {
		t.Fatal("incorrect shared LRU/completion state")
	}
	if _, err := d.readAt(make([]byte, 1), 0, true); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unverified bytes visible to player")
	}
	if _, err := os.Stat(filepath.Join(c.dir, b.key.hash.HexString()+"-0.piece")); !os.IsNotExist(err) {
		t.Fatal("evicted file still on disk")
	}
}
