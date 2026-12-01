package hardwarequalification

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

type TransportConfig struct {
	Endpoint, Authority, BearerToken string
	BearerTokenFile                  string
	CA, Certificate, Key             []byte
	Timeout                          time.Duration
	MaxResponseBytes                 int64
}

type AuthorityReader struct {
	endpoint, authority, token string
	tokenFile                  string
	client                     *http.Client
	limit                      int64
}

type Metadata struct {
	Name              string     `json:"name"`
	Namespace         string     `json:"namespace"`
	UID               string     `json:"uid"`
	ResourceVersion   string     `json:"resourceVersion"`
	DeletionTimestamp *time.Time `json:"deletionTimestamp"`
}

type Object struct {
	Metadata Metadata `json:"metadata"`
	Spec     struct {
		Identity struct {
			SystemUUID string `json:"systemUUID"`
		} `json:"identity"`
	} `json:"spec"`
	ObservedAt time.Time `json:"-"`
}

func NewAuthorityReader(config TransportConfig) (*AuthorityReader, error) {
	if config.BearerTokenFile != "" {
		var err error
		config.BearerToken, err = readBearerToken(config.BearerTokenFile)
		if err != nil {
			return nil, err
		}
	}
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil || !validOrigin(endpoint) || endpoint.Host != strings.ToLower(endpoint.Host) || config.Authority != endpoint.Host || config.Timeout <= 0 || config.Timeout > 2*time.Minute || config.MaxResponseBytes < 1024 || config.MaxResponseBytes > 8<<20 {
		return nil, ErrAuthorityUnavailable
	}
	hasCert := len(config.Certificate) > 0 || len(config.Key) > 0
	if (!hasCert && config.BearerToken == "") || strings.ContainsAny(config.BearerToken, "\r\n") {
		return nil, ErrAuthorityUnavailable
	}
	transportTLS := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(config.CA) > 0 {
		transportTLS.RootCAs = x509.NewCertPool()
		if !transportTLS.RootCAs.AppendCertsFromPEM(config.CA) {
			return nil, ErrAuthorityUnavailable
		}
	}
	if hasCert {
		certificate, err := tls.X509KeyPair(config.Certificate, config.Key)
		if err != nil {
			return nil, ErrAuthorityUnavailable
		}
		transportTLS.Certificates = []tls.Certificate{certificate}
	}
	return &AuthorityReader{endpoint: strings.TrimRight(config.Endpoint, "/"), authority: config.Authority, token: config.BearerToken, tokenFile: config.BearerTokenFile, limit: config.MaxResponseBytes,
		client: &http.Client{Timeout: config.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("inventory redirects forbidden") },
			Transport: &http.Transport{TLSClientConfig: transportTLS, MaxConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: config.Timeout, MaxResponseHeaderBytes: 16 << 10},
		},
	}, nil
}

func readBearerToken(filename string) (string, error) {
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", ErrAuthorityUnavailable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrAuthorityUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	token := strings.TrimSpace(string(body))
	if err != nil || len(body) > 1<<20 || token == "" || strings.ContainsAny(token, "\r\n") {
		return "", ErrAuthorityUnavailable
	}
	return token, nil
}

func (reader *AuthorityReader) Close() { reader.client.CloseIdleConnections() }

func (reader *AuthorityReader) Authority() string { return reader.authority }

func (reader *AuthorityReader) read(ctx context.Context, path, namespace, name, uid string) (Object, error) {
	var object Object
	if !deviceName.MatchString(name) || !identifier.MatchString(uid) {
		return object, ErrAuthorityUnavailable
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, reader.endpoint+path, nil)
	if err != nil {
		return object, ErrAuthorityUnavailable
	}
	request.Header.Set("Accept", "application/json")
	token := reader.token
	if reader.tokenFile != "" {
		token, err = readBearerToken(reader.tokenFile)
		if err != nil {
			return object, err
		}
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := reader.client.Do(request)
	if err != nil {
		return object, ErrAuthorityUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return object, ErrAuthorityUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, reader.limit+1))
	if err != nil || int64(len(body)) > reader.limit || json.Unmarshal(body, &object) != nil || ctx.Err() != nil {
		return Object{}, ErrAuthorityUnavailable
	}
	metadata := object.Metadata
	if metadata.Name != name || metadata.Namespace != namespace || metadata.UID != uid || metadata.ResourceVersion == "" || metadata.DeletionTimestamp != nil {
		return Object{}, ErrAuthorityUnavailable
	}
	object.ObservedAt = time.Now()
	return object, nil
}

func (reader *AuthorityReader) Project(ctx context.Context, name, uid string) (Object, error) {
	if !deviceName.MatchString(name) {
		return Object{}, ErrAuthorityUnavailable
	}
	return reader.read(ctx, "/apis/resourcemanager.miloapis.com/v1alpha1/projects/"+name, "", name, uid)
}

func (reader *AuthorityReader) Device(ctx context.Context, project, namespace, name, uid string) (Object, error) {
	if !deviceName.MatchString(project) || !deviceName.MatchString(namespace) || !deviceName.MatchString(name) {
		return Object{}, ErrAuthorityUnavailable
	}
	return reader.read(ctx, "/apis/resourcemanager.miloapis.com/v1alpha1/projects/"+project+"/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/"+namespace+"/devices/"+name, namespace, name, uid)
}
