package transcription

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sample = "ID3\x04\x00\x00\x00\x00\x00\x03tag\xff\xfb\x90\x64audio"

func fixture(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	c, err := New(s.URL+"/v1/", "", "secret", "model-id")
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = s.Client().Transport
	return c
}

func TestUpload(t *testing.T) {
	for name, audio := range map[string]string{
		"voice.ogg": "OggS" + strings.Repeat("\x00", 22) + "\x01\x13OpusHead",
		"voice.m4a": mp4("isom", "soun"),
		"voice.mp3": sample,
	} {
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.RequestURI() != "/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer secret" {
				t.Error("wrong request")
			}
			f, meta, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = f.Close() }()
			b, err := io.ReadAll(f)
			if err != nil || meta.Filename != name || string(b) != audio || r.FormValue("model") != "model-id" || len(r.MultipartForm.Value) != 1 || len(r.MultipartForm.File) != 1 {
				t.Error("wrong fields")
			}
			_, _ = fmt.Fprint(w, `{"text":"Привет!","usage":{}}`)
		})
		if s, err := c.Transcribe(t.Context(), []byte(audio), nil); err != nil || s != "Привет!" {
			t.Fatal(err, s)
		}
	}
	if filename([]byte("\xff\xfb\x90\x64")) != "voice.mp3" {
		t.Fatal("MPEG frame")
	}
}

func TestSafeFailure(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want error
	}{
		{401, "secret", ErrAccess}, {403, "private", ErrAccess}, {500, "private", ErrProvider}, {302, "private", ErrProvider},
		{200, `{"text":"   "}`, ErrEmpty}, {200, "private", ErrProvider}, {200, strings.Repeat("x", 1<<20+1), ErrProvider},
	} {
		var calls atomic.Int32
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Location", "/other")
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.body)
		})
		if s, err := c.Transcribe(t.Context(), []byte(sample), nil); !errors.Is(err, tc.want) || s != "" || calls.Load() != 1 {
			t.Fatal(tc.code, err)
		}
	}
	for _, raw := range []string{"", "OggS", "OggS" + strings.Repeat("\xff", 32), "RIFF", "\xff\xff\xff\xff"} {
		if _, err := new(Client).Transcribe(t.Context(), []byte(raw), func(bool) { t.Fatal("counted invalid audio") }); !errors.Is(err, ErrFormat) {
			t.Fatal(err)
		}
	}
}

func TestRetry(t *testing.T) {
	for _, tc := range []struct {
		delay   string
		recover bool
		calls   int32
		want    error
	}{
		{"0", true, 2, nil}, {"0", false, 2, ErrLimited}, {"300", false, 1, ErrLimited}, {time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), false, 1, ErrLimited},
	} {
		var calls atomic.Int32
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 2 && tc.recover {
				_, _ = fmt.Fprint(w, `{"text":"done"}`)
				return
			}
			w.Header().Set("Retry-After", tc.delay)
			w.WriteHeader(429)
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var attempts int32
		_, err := c.Transcribe(ctx, []byte(sample), func(first bool) {
			if first != (attempts == 0) {
				t.Error("wrong first attempt flag")
			}
			attempts++
		})
		cancel()
		if !errors.Is(err, tc.want) || calls.Load() != tc.calls || attempts != tc.calls {
			t.Fatal(tc, err, calls.Load())
		}
	}
}

func TestNoReplay(t *testing.T) {
	var calls atomic.Int32
	c := fixture(t, func(http.ResponseWriter, *http.Request) { calls.Add(1); panic(http.ErrAbortHandler) })
	if _, err := c.Transcribe(t.Context(), []byte(sample), nil); !errors.Is(err, ErrProvider) || calls.Load() != 1 {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Transcribe(ctx, []byte(sample), func(bool) { t.Fatal("counted cancellation") }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ctx, cancel = context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	if _, err := c.Transcribe(ctx, []byte(sample), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestTransport(t *testing.T) {
	for _, s := range []string{"http://host", "https://secret@host", "https://host?q=secret"} {
		if _, err := New(s, "", "secret", "model"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"", "socks5://host:123", "https://host:123", "ftp://host"} {
		c, err := New("https://example.org", p, "secret", "model")
		if strings.HasPrefix(p, "ftp") {
			if err == nil {
				t.Fatal("accepted ftp")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		proxy := c.http.Transport.(*http.Transport).Proxy
		if p == "" {
			if proxy != nil {
				t.Fatal("unexpected proxy")
			}
			continue
		}
		if u, err := proxy(nil); err != nil || u.String() != p {
			t.Fatal(u, err)
		}
	}
}

func mp4(brand, handler string) string {
	box := func(kind, data string) string { return "\x00\x00\x00" + string(rune(len(data)+8)) + kind + data }
	return box("ftyp", brand) + box("moov", box("trak", box("mdia", box("hdlr", strings.Repeat("\x00", 8)+handler))))
}

func TestHeaderAndDeadline(t *testing.T) {
	for _, v := range []string{sample[:13], sample[:13] + "\xff\xf1\x50\x80", mp4("isom", "vide"), mp4("M4A ", "soun")[:22]} {
		if filename([]byte(v)) != "" {
			t.Fatal("invalid voice accepted")
		}
	}
	if filename([]byte(mp4("M4A ", "soun"))) != "voice.m4a" {
		t.Fatal("M4A")
	}
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(429)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer time.AfterFunc(3*time.Second, cancel).Stop()
	if _, err := c.Transcribe(ctx, []byte(sample), nil); !errors.Is(err, ErrLimited) {
		t.Fatal(err)
	}
}

func TestShutdownBeforeAttempt(t *testing.T) {
	for _, before := range []bool{false, true} {
		shutdown := make(chan struct{})
		var calls atomic.Int32
		c := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 && !before {
				close(shutdown)
			}
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		c.Shutdown = shutdown
		want := int32(1)
		if before {
			close(shutdown)
			want = 0
		}
		var attempts int32
		_, err := c.Transcribe(t.Context(), []byte(sample), func(bool) { attempts++ })
		if !errors.Is(err, context.Canceled) || calls.Load() != want || attempts != want {
			t.Fatal(err, calls.Load(), attempts)
		}
	}
}
