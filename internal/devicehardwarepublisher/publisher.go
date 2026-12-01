package devicehardwarepublisher

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
)

type Publisher struct {
	config        Config
	configPath    string
	configBytes   []byte
	configInvalid bool
	authority     authority
	http          *http.Client
	mu            sync.Mutex
	session       string
	since         time.Time
	previous      []projection.Binding
}

func New(path string) (*Publisher, error) {
	c, b, e := ReadConfig(path)
	if e != nil {
		return nil, e
	}
	a, e := newAuthority(c)
	if e != nil {
		return nil, e
	}
	return &Publisher{config: c, configPath: path, configBytes: b, authority: a, http: &http.Client{Timeout: time.Duration(c.TimeoutSeconds) * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (p *Publisher) reset() { p.session = ""; p.since = time.Time{}; p.previous = nil }
func same(a, b []projection.Binding) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Device.UID != b[i].Device.UID || a[i].Device.Evidence.Revision != b[i].Device.Evidence.Revision || a[i].Project.UID != b[i].Project.UID || a[i].Project.Evidence.Revision != b[i].Project.Evidence.Revision {
			return false
		}
	}
	return true
}

// ServeHTTP performs no background collection, caching, retries, or writes.
// Overlapping scrapes fail closed instead of queueing authority observations.
func (p *Publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/metrics" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !p.mu.TryLock() {
		http.Error(w, "scrape in progress", http.StatusServiceUnavailable)
		return
	}
	defer p.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(p.config.TimeoutSeconds)*time.Second)
	defer cancel()
	output, e := p.collect(ctx)
	if e != nil {
		p.reset()
		message := "hardware evidence unavailable"
		if errors.Is(e, ErrSourceTimestampMismatch) {
			message = ErrSourceTimestampMismatch.Error()
		}
		if errors.Is(e, ErrSourceConflict) {
			message = ErrSourceConflict.Error()
		}
		http.Error(w, message, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(output)
}
func (p *Publisher) collect(ctx context.Context) ([]byte, error) {
	if p.configInvalid {
		return nil, ErrInvalid
	}
	_, raw, e := ReadConfig(p.configPath)
	if e != nil || !bytes.Equal(raw, p.configBytes) {
		p.configInvalid = true
		return nil, ErrInvalid
	}
	before, e := p.authority.read(ctx, p.config)
	if e != nil {
		return nil, e
	}
	if p.session == "" || !same(p.previous, before) {
		p.reset()
		var nonce [16]byte
		if _, e := rand.Read(nonce[:]); e != nil {
			return nil, e
		}
		p.session = hex.EncodeToString(nonce[:])
		p.since = time.Now()
		p.previous = before
		return nil, nil // never backfill observations preceding authenticated session
	}
	var readings []projection.Reading
	for i := range before {
		before[i].Device.OwnershipID = p.session
		before[i].Device.OwnedSince = p.since
		values, e := readSource(ctx, p.http, p.config, p.config.Devices[i], before[i], time.Now())
		if e != nil {
			return nil, e
		}
		readings = append(readings, values...)
	}
	after, e := p.authority.read(ctx, p.config)
	if e != nil || !same(before, after) {
		return nil, ErrInvalid
	}
	_, raw, e = ReadConfig(p.configPath)
	if e != nil || !bytes.Equal(raw, p.configBytes) {
		p.configInvalid = true
		return nil, ErrInvalid
	}
	now := time.Now()
	for i := range after {
		after[i].Device.OwnershipID = p.session
		after[i].Device.OwnedSince = p.since
		after[i].Mapping.Evidence.ObservedAt = now
	}
	snapshot := projection.Snapshot{Complete: true, Evidence: projection.Evidence{Revision: p.session, ObservedAt: now}, Bindings: after}
	series, e := projection.ProjectReadings(now, projection.Policy{MaxAuthorityAge: time.Duration(p.config.TimeoutSeconds) * time.Second, MaxSampleAge: time.Duration(p.config.MaxSampleAgeSeconds) * time.Second}, snapshot, readings)
	if e != nil {
		return nil, e
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var output bytes.Buffer
	for _, s := range series {
		fmt.Fprintf(&output, "%s{", s.Name)
		keys := make([]string, 0, len(s.Labels))
		for k := range s.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i > 0 {
				output.WriteByte(',')
			}
			fmt.Fprintf(&output, "%s=%s", k, strconv.Quote(s.Labels[k]))
		}
		fmt.Fprintf(&output, "} %s %d\n", strconv.FormatFloat(s.Value, 'g', -1, 64), s.Timestamp.UnixMilli())
	}
	p.previous = after
	return output.Bytes(), nil
}
