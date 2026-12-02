package hardwaretelemetrydiscovery

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const maxBody = 2 << 20
const maxRequests = 128

type reader struct {
	ctx        context.Context
	base       *url.URL
	client     *http.Client
	credential Credential
	requests   int
}

func newReader(ctx context.Context, endpoint string, credential Credential) (*reader, error) {
	base, err := url.Parse(endpoint)
	pin, pinErr := hex.DecodeString(credential.SPKISHA256)
	if err != nil || pinErr != nil || len(pin) != sha256.Size || credential.Username == "" || credential.Password == "" || strings.ContainsAny(credential.Username, ":\r\n") {
		return nil, ErrDiscovery
	}
	configuration := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	configuration.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return ErrDiscovery
		}
		certificate := state.PeerCertificates[0]
		digest := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
		now := time.Now()
		if subtle.ConstantTimeCompare(pin, digest[:]) != 1 || now.Before(certificate.NotBefore) || now.After(certificate.NotAfter) {
			return ErrDiscovery
		}
		return nil
	}
	return &reader{ctx: ctx, base: base, credential: credential, client: &http.Client{
		Timeout:       45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrDiscovery },
		Transport: &http.Transport{TLSClientConfig: configuration, MaxConnsPerHost: 1, DisableCompression: true,
			ResponseHeaderTimeout: 45 * time.Second, MaxResponseHeaderBytes: 16 << 10},
	}}, nil
}

func (read *reader) resolve(from *url.URL, link string) (*url.URL, error) {
	reference, err := url.Parse(link)
	if err != nil || link == "" || reference.User != nil || reference.Opaque != "" || reference.RawQuery != "" || reference.ForceQuery || reference.Fragment != "" || strings.Contains(link, "#") || reference.RawPath != "" || strings.ContainsAny(link, "\\%") {
		return nil, ErrDiscovery
	}
	for _, segment := range strings.Split(reference.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, ErrDiscovery
		}
	}
	resolved := from.ResolveReference(reference)
	clean := path.Clean(resolved.Path)
	if resolved.Scheme != read.base.Scheme || resolved.Host != read.base.Host || (clean != "/redfish/v1" && !strings.HasPrefix(clean, "/redfish/v1/")) || clean != strings.TrimSuffix(resolved.Path, "/") {
		return nil, ErrDiscovery
	}
	return resolved, nil
}

func (read *reader) get(from *url.URL, link string, result any) (*url.URL, error) {
	endpoint, err := read.resolve(from, link)
	if err != nil || read.requests >= maxRequests || read.ctx.Err() != nil {
		return nil, ErrDiscovery
	}
	read.requests++
	request, err := http.NewRequestWithContext(read.ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, ErrDiscovery
	}
	request.SetBasicAuth(read.credential.Username, read.credential.Password)
	request.Header.Set("Accept", "application/json")
	response, err := read.client.Do(request)
	if err != nil {
		return nil, ErrDiscovery
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, ErrDiscovery
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(body) > maxBody || len(strings.TrimSpace(string(body))) == 0 || strings.TrimSpace(string(body))[0] != '{' || json.Unmarshal(body, result) != nil {
		return nil, ErrDiscovery
	}
	return endpoint, nil
}

func (read *reader) members(from *url.URL, link string) ([]string, error) {
	var members []string
	pages, seen := map[string]bool{}, map[string]bool{}
	expected := -1
	for link != "" {
		var page struct {
			Members []reference
			Count   *int   `json:"Members@odata.count"`
			Next    string `json:"Members@odata.nextLink"`
		}
		endpoint, err := read.resolve(from, link)
		if err != nil || pages[endpoint.String()] || len(pages) >= 16 {
			return nil, ErrDiscovery
		}
		pages[endpoint.String()] = true
		if _, err = read.get(from, link, &page); err != nil || page.Members == nil {
			return nil, ErrDiscovery
		}
		if page.Count != nil {
			if *page.Count < 0 || *page.Count > 1024 || (expected >= 0 && expected != *page.Count) {
				return nil, ErrDiscovery
			}
			expected = *page.Count
		}
		for _, member := range page.Members {
			resolved, err := read.resolve(endpoint, member.ID)
			if err != nil || seen[resolved.String()] || len(members) >= 1024 {
				return nil, ErrDiscovery
			}
			seen[resolved.String()] = true
			members = append(members, resolved.String())
		}
		from, link = endpoint, page.Next
	}
	if expected >= 0 && expected != len(members) {
		return nil, ErrDiscovery
	}
	return members, nil
}
