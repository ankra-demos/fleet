package devicehardwarepublisher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	projection "go.datum.net/fleet/internal/devicehardwaremetrics"
)

const successFamily = "fleet_hardware_collection_success"
const coverageFamily = "fleet_hardware_coverage_complete"
const startedFamily = "fleet_hardware_collection_started_timestamp_seconds"

var ErrSourceTimestampMismatch = errors.New("source_timestamp_mismatch: latest source diagnostics must retain one original scrape timestamp")
var ErrSourceConflict = errors.New("source_identity_conflict: duplicate diagnostic identity")

type matrixSeries struct {
	Metric map[string]string   `json:"metric"`
	Values [][]json.RawMessage `json:"values"`
}
type queryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string         `json:"resultType"`
		Result     []matrixSeries `json:"result"`
	} `json:"data"`
	Warnings []string `json:"warnings"`
}
type sample struct {
	labels    map[string]string
	timestamp time.Time
	value     float64
}

// A range selector in an instant query returns original stored sample times.
// query_range and an instant vector would return evaluation times instead.
func readSource(ctx context.Context, h *http.Client, c Config, m DeviceMapping, b projection.Binding, now time.Time) ([]projection.Reading, error) {
	u, _ := url.Parse(c.PrometheusURL)
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/query"
	families := []string{"up", successFamily, coverageFamily, startedFamily, projection.FanFamily, projection.TemperatureFamily}
	selector := fmt.Sprintf(`{__name__=~%s,job=%s,cluster=%s,device_uid=%s,instance=%s}[%ds]`, strconv.Quote(strings.Join(families, "|")), strconv.Quote(c.Job), strconv.Quote(c.Cluster), strconv.Quote(m.UID), strconv.Quote(m.Instance), c.MaxSampleAgeSeconds)
	q := u.Query()
	q.Set("query", selector)
	q.Set("time", strconv.FormatFloat(float64(now.UnixNano())/1e9, 'f', 9, 64))
	q.Set("timeout", strconv.Itoa(c.TimeoutSeconds)+"s")
	u.RawQuery = q.Encode()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, e
	}
	response, e := h.Do(req)
	if e != nil {
		return nil, e
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, ErrInvalid
	}
	data, e := io.ReadAll(io.LimitReader(response.Body, c.MaxResponseBytes+1))
	if e != nil || int64(len(data)) > c.MaxResponseBytes {
		return nil, ErrInvalid
	}
	var result queryResponse
	if json.Unmarshal(data, &result) != nil || result.Status != "success" || result.Data.ResultType != "matrix" || len(result.Warnings) != 0 || len(result.Data.Result) > len(m.Sensors)+4 {
		return nil, ErrInvalid
	}
	latest := make([]sample, 0, len(result.Data.Result))
	diagnostics := map[string]sample{}
	for _, series := range result.Data.Result {
		labels := series.Metric
		family := labels["__name__"]
		if labels["job"] != c.Job || labels["cluster"] != c.Cluster || labels["device_uid"] != m.UID || labels["instance"] != m.Instance {
			return nil, ErrInvalid
		}
		allowed := false
		for _, f := range families {
			if family == f {
				allowed = true
			}
		}
		if !allowed || len(series.Values) == 0 || len(series.Values) > 10000 {
			return nil, ErrInvalid
		}
		var last sample
		for _, pair := range series.Values {
			if len(pair) != 2 {
				return nil, ErrInvalid
			}
			var ts float64
			var value string
			if json.Unmarshal(pair[0], &ts) != nil || json.Unmarshal(pair[1], &value) != nil || math.IsNaN(ts) || math.IsInf(ts, 0) || ts <= 0 || ts > float64(now.UnixNano())/1e9 {
				return nil, ErrInvalid
			}
			parsed, e := strconv.ParseFloat(value, 64)
			if e != nil {
				return nil, ErrInvalid
			}
			// Prometheus storage timestamps have millisecond precision. Round the
			// floating JSON seconds before conversion to avoid losing one millisecond.
			t := time.UnixMilli(int64(math.Round(ts * 1000)))
			if !last.timestamp.IsZero() && !t.After(last.timestamp) {
				return nil, ErrInvalid
			}
			last = sample{labels: labels, timestamp: t, value: parsed}
		}
		latest = append(latest, last)
		if family != projection.FanFamily && family != projection.TemperatureFamily {
			if _, exists := diagnostics[family]; exists {
				return nil, ErrSourceConflict
			}
			diagnostics[family] = last
		}
	}
	up, ok := diagnostics["up"]
	if !ok || up.value != 1 || !freshSource(now, up.timestamp, c) {
		return nil, ErrInvalid
	}
	success, ok := diagnostics[successFamily]
	if !ok || success.value != 1 {
		return nil, ErrInvalid
	}
	coverage, ok := diagnostics[coverageFamily]
	if !ok || (coverage.value != 0 && coverage.value != 1) {
		return nil, ErrInvalid
	}
	started, ok := diagnostics[startedFamily]
	if !ok || math.IsNaN(started.value) || math.IsInf(started.value, 0) || started.value <= 0 || started.value > float64(now.UnixNano())/1e9 {
		return nil, ErrInvalid
	}
	if !success.timestamp.Equal(up.timestamp) || !coverage.timestamp.Equal(up.timestamp) || !started.timestamp.Equal(up.timestamp) {
		return nil, ErrSourceTimestampMismatch
	}
	collectionStart := secondsTime(started.value)
	// Prometheus stamps a scrape at request start, which can precede the
	// collector's own start by milliseconds. Both clocks must be fresh and later
	// than this observation session; neither proves BMC measurement freshness.
	if !freshSource(now, collectionStart, c) || !collectionStart.After(b.Device.OwnedSince) || !collectionStart.After(b.Mapping.ValidSince) || math.Abs(collectionStart.Sub(up.timestamp).Seconds()) > float64(c.TimeoutSeconds) {
		return nil, ErrInvalid
	}
	readings := []projection.Reading{}
	seen := map[projection.Sensor]bool{}
	for _, s := range latest {
		f := s.labels["__name__"]
		if f != projection.FanFamily && f != projection.TemperatureFamily {
			continue
		}
		// Missing sensors remain in matrix lookback. Only this exact scrape's
		// samples may be paired with its successful diagnostics.
		if !s.timestamp.Equal(up.timestamp) {
			continue
		}
		var match *SensorMapping
		for i := range m.Sensors {
			v := &m.Sensors[i]
			if v.Family == f && v.ID == s.labels["id"] && v.Name == s.labels["name"] && v.Units == s.labels["units"] && v.Context == s.labels["context"] {
				match = v
				break
			}
		}
		if match == nil {
			return nil, ErrInvalid
		}
		sensor := projection.Sensor{Family: f, Component: match.Component}
		if seen[sensor] {
			return nil, ErrInvalid
		}
		seen[sensor] = true
		value := s.value
		readings = append(readings, projection.Reading{DeviceUID: m.UID, OwnershipID: b.Device.OwnershipID, MappingRevision: m.Revision, ProjectUID: b.Project.UID, ProjectAuthority: b.Project.AuthorityID, Sensor: sensor, Value: &value, ObservedAt: s.timestamp})
	}
	return readings, nil
}
func secondsTime(s float64) time.Time {
	whole, frac := math.Modf(s)
	return time.Unix(int64(whole), int64(frac*1e9))
}
func freshSource(now, t time.Time, c Config) bool {
	return !t.IsZero() && !t.After(now) && now.Sub(t) < time.Duration(c.MaxSampleAgeSeconds)*time.Second
}
