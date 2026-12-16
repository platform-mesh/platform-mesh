/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package scim implements idm.UserDirectory against an external SCIM 2.0
// (RFC 7643 / RFC 7644) user directory endpoint.
package scim

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/cache"
	"go.platform-mesh.io/iam-service/pkg/config"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/idm"
	"go.platform-mesh.io/iam-service/pkg/resolver/transformer"
)

const (
	defaultPageSize            = 100
	defaultTimeout             = 10 * time.Second
	defaultEmailFilterTemplate = `emails.value eq "%s"`
	fallbackUserFilterTemplate = `userName eq "%s"`
	maxResponseBytes           = 10 << 20
	maxTokenFileBytes          = 64 << 10
	maxPages                   = 1000
	enrichConcurrency          = 8
	cacheScope                 = "scim"
)

var (
	_ idm.UserDirectory   = (*Directory)(nil)
	_ idm.InviteSupporter = (*Directory)(nil)
)

type listResponse struct {
	TotalResults int        `json:"totalResults"`
	StartIndex   int        `json:"startIndex"`
	ItemsPerPage int        `json:"itemsPerPage"`
	Resources    []resource `json:"Resources"`
}

type resource struct {
	ID          string     `json:"id"`
	UserName    string     `json:"userName"`
	DisplayName string     `json:"displayName,omitempty"`
	Active      *bool      `json:"active,omitempty"`
	Name        *scimName  `json:"name,omitempty"`
	Emails      []multiVal `json:"emails,omitempty"`
}

type scimName struct {
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

type multiVal struct {
	Value   string `json:"value"`
	Primary bool   `json:"primary,omitempty"`
}

// Directory implements idm.UserDirectory against a SCIM 2.0 /Users endpoint.
type Directory struct {
	baseURL             string
	bearerToken         string
	bearerTokenFile     string
	emailFilterTemplate string
	pageSize            int
	httpClient          *http.Client
	userCache           *cache.UserCache
	transformer         *transformer.UserTransformer
}

// New creates a SCIM 2.0 Directory client from cfg.
func New(cfg *config.ServiceConfig) (*Directory, error) {
	if cfg == nil {
		return nil, errors.New("service config is required")
	}

	httpClient, err := buildHTTPClient(cfg.SCIM)
	if err != nil {
		return nil, err
	}

	return newWithClient(cfg, httpClient)
}

func newWithClient(cfg *config.ServiceConfig, httpClient *http.Client) (*Directory, error) {
	parsed, err := url.Parse(strings.TrimSpace(cfg.SCIM.BaseURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("scim base URL must be a valid http or https URL")
	}

	pageSize := cfg.SCIM.PageSize
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}

	filterTemplate := strings.TrimSpace(cfg.SCIM.EmailFilterTemplate)
	if filterTemplate == "" {
		filterTemplate = defaultEmailFilterTemplate
	}
	if !strings.Contains(filterTemplate, "%s") {
		return nil, errors.New("scim email filter template must contain %%s placeholder")
	}

	var userCache *cache.UserCache
	if cfg.SCIM.Cache.Enabled {
		ttl := cfg.SCIM.Cache.TTL
		if ttl <= 0 {
			ttl = time.Hour
		}
		userCache = cache.NewUserCache(ttl)
	}

	return &Directory{
		baseURL:             strings.TrimRight(parsed.String(), "/"),
		bearerToken:         strings.TrimSpace(cfg.SCIM.BearerToken),
		bearerTokenFile:     strings.TrimSpace(cfg.SCIM.BearerTokenFile),
		emailFilterTemplate: filterTemplate,
		pageSize:            pageSize,
		httpClient:          httpClient,
		userCache:           userCache,
		transformer:         transformer.NewUserTransformer(&cfg.JWT),
	}, nil
}

func buildHTTPClient(cfg config.SCIMConfig) (*http.Client, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile := strings.TrimSpace(cfg.CAFile); caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, errors.Wrap(err, "failed to read SCIM CA file")
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("SCIM CA file contains no valid certificates")
		}
		tlsCfg.RootCAs = pool
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("scim redirects are not allowed")
		},
	}, nil
}

// SupportsInvites reports that SCIM directories are read-only user sources and
// do not create Keycloak Invite resources.
func (d *Directory) SupportsInvites() bool {
	return false
}

// UserByMail looks up a single user by email in the SCIM /Users endpoint.
func (d *Directory) UserByMail(ctx context.Context, email string) (*graph.User, error) {
	clean := d.transformer.StripPrefix(email)
	if clean == "" {
		return nil, nil
	}

	cacheKey := strings.ToLower(clean)
	if d.userCache != nil {
		if cached := d.userCache.Get(cacheScope, cacheKey); cached != nil {
			return copyUser(cached), nil
		}
	}

	resp, statusCode, err := d.queryUsers(ctx, fmt.Sprintf(d.emailFilterTemplate, escapeSCIMFilterValue(clean)), 1, 2)
	if err == nil && statusCode == http.StatusBadRequest && d.emailFilterTemplate == defaultEmailFilterTemplate {
		// Some SCIM servers only support filtering on userName.
		resp, statusCode, err = d.queryUsers(ctx, fmt.Sprintf(fallbackUserFilterTemplate, escapeSCIMFilterValue(clean)), 1, 2)
	}
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusNotFound {
		return nil, nil
	}
	if statusCode != http.StatusOK {
		return nil, errors.New("scim API returned status %d for user %s", statusCode, sanitizeEmail(clean))
	}

	var matches []*graph.User
	for _, res := range resp.Resources {
		u := toGraphUser(res)
		if u == nil {
			continue
		}
		if strings.EqualFold(u.Email, clean) || strings.EqualFold(res.UserName, clean) {
			matches = append(matches, u)
		}
	}

	if len(matches) == 0 {
		return nil, nil
	}
	if len(matches) > 1 {
		return nil, errors.New("expected 1 user, got %d for email %s", len(matches), sanitizeEmail(clean))
	}

	if d.userCache != nil {
		d.userCache.Set(cacheScope, cacheKey, copyUser(matches[0]))
	}
	return matches[0], nil
}

// GetUsers returns all active users from the SCIM /Users endpoint across pages.
func (d *Directory) GetUsers(ctx context.Context) ([]*graph.User, error) {
	log := logger.LoadLoggerFromContext(ctx)
	users := make([]*graph.User, 0)
	startIndex := 1

	for range maxPages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		resp, statusCode, err := d.queryUsers(ctx, "", startIndex, d.pageSize)
		if err != nil {
			return nil, err
		}
		if statusCode != http.StatusOK {
			return nil, errors.New("scim API returned status %d while listing users", statusCode)
		}
		if len(resp.Resources) == 0 {
			break
		}

		for _, res := range resp.Resources {
			if res.Active != nil && !*res.Active {
				continue
			}
			u := toGraphUser(res)
			if u == nil {
				continue
			}
			users = append(users, u)
			if d.userCache != nil {
				d.userCache.Set(cacheScope, strings.ToLower(u.Email), copyUser(u))
				if res.ID != "" {
					d.userCache.Set(cacheScope, "id:"+strings.ToLower(res.ID), copyUser(u))
				}
			}
		}

		if len(resp.Resources) < d.pageSize {
			break
		}
		if resp.TotalResults > 0 && startIndex+len(resp.Resources)-1 >= resp.TotalResults {
			break
		}
		startIndex += len(resp.Resources)
	}

	log.Debug().Int("user_count", len(users)).Msg("Fetched users from SCIM directory")
	return users, nil
}

// EnrichUserRoles enriches role assignment users in-place using the SCIM directory.
func (d *Directory) EnrichUserRoles(ctx context.Context, userRoles []*graph.UserRoles) error {
	if len(userRoles) == 0 {
		return nil
	}

	uniqueIDs := make([]string, 0)
	seen := make(map[string]struct{})
	for _, ur := range userRoles {
		if ur == nil || ur.User == nil {
			continue
		}
		clean := d.transformer.StripPrefix(ur.User.Email)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		uniqueIDs = append(uniqueIDs, clean)
	}

	if len(uniqueIDs) == 0 {
		return nil
	}

	resolved := make(map[string]*graph.User, len(uniqueIDs))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(enrichConcurrency)

	for _, id := range uniqueIDs {
		g.Go(func() error {
			var u *graph.User
			var err error
			if strings.Contains(id, "@") {
				u, err = d.UserByMail(gctx, id)
			} else {
				u, err = d.userByID(gctx, id)
			}
			if err != nil {
				return errors.Wrap(err, "failed to look up user %s in SCIM directory", sanitizeEmail(id))
			}
			if u != nil {
				mu.Lock()
				resolved[strings.ToLower(id)] = u
				mu.Unlock()
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return err
	}

	for _, ur := range userRoles {
		if ur == nil || ur.User == nil {
			continue
		}
		clean := d.transformer.StripPrefix(ur.User.Email)
		ur.User.Email = clean
		if found, ok := resolved[strings.ToLower(clean)]; ok {
			ur.User.UserID = found.UserID
			ur.User.FirstName = found.FirstName
			ur.User.LastName = found.LastName
			if found.Email != "" {
				ur.User.Email = found.Email
			}
		} else if ur.User.UserID == "" {
			ur.User.UserID = d.transformer.FormatUserID(clean)
		}
	}

	return nil
}

// userByID looks up a single SCIM user by resource ID (GET /Users/{id}),
// falling back to a userName filter when the resource endpoint returns 404.
func (d *Directory) userByID(ctx context.Context, id string) (*graph.User, error) {
	clean := d.transformer.StripPrefix(id)
	if clean == "" {
		return nil, nil
	}

	cacheKey := "id:" + strings.ToLower(clean)
	if d.userCache != nil {
		if cached := d.userCache.Get(cacheScope, cacheKey); cached != nil {
			return copyUser(cached), nil
		}
	}

	res, statusCode, err := d.getUserResource(ctx, clean)
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusOK && res != nil {
		u := toGraphUser(*res)
		if u != nil && d.userCache != nil {
			d.userCache.Set(cacheScope, cacheKey, copyUser(u))
		}
		return u, nil
	}
	if statusCode != http.StatusNotFound {
		return nil, errors.New("scim API returned status %d for user %s", statusCode, sanitizeEmail(clean))
	}

	resp, filterStatus, err := d.queryUsers(ctx, fmt.Sprintf(fallbackUserFilterTemplate, escapeSCIMFilterValue(clean)), 1, 2)
	if err != nil {
		return nil, err
	}
	if filterStatus == http.StatusNotFound || len(resp.Resources) == 0 {
		return nil, nil
	}
	if filterStatus != http.StatusOK {
		return nil, errors.New("scim API returned status %d for user %s", filterStatus, sanitizeEmail(clean))
	}
	if len(resp.Resources) > 1 {
		return nil, errors.New("expected 1 user, got %d for user %s", len(resp.Resources), sanitizeEmail(clean))
	}
	u := toGraphUser(resp.Resources[0])
	if u != nil && d.userCache != nil {
		d.userCache.Set(cacheScope, cacheKey, copyUser(u))
	}
	return u, nil
}

func (d *Directory) getUserResource(ctx context.Context, id string) (*resource, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+"/Users/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, 0, errors.Wrap(err, "failed to build SCIM user request")
	}
	req.Header.Set("Accept", "application/scim+json, application/json")

	token, err := d.readBearerToken()
	if err != nil {
		return nil, 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, 0, errors.Wrap(err, "failed to query SCIM user resource")
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, nil
	}

	var out resource
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return nil, resp.StatusCode, errors.Wrap(err, "failed to decode SCIM user response")
	}
	return &out, resp.StatusCode, nil
}

func (d *Directory) queryUsers(ctx context.Context, filter string, startIndex, count int) (*listResponse, int, error) {
	u, err := url.Parse(d.baseURL + "/Users")
	if err != nil {
		return nil, 0, errors.Wrap(err, "failed to build SCIM Users URL")
	}

	q := u.Query()
	if filter != "" {
		q.Set("filter", filter)
	}
	if startIndex > 0 {
		q.Set("startIndex", strconv.Itoa(startIndex))
	}
	if count > 0 {
		q.Set("count", strconv.Itoa(count))
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, 0, errors.Wrap(err, "failed to build SCIM request")
	}
	req.Header.Set("Accept", "application/scim+json, application/json")

	token, err := d.readBearerToken()
	if err != nil {
		return nil, 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, 0, errors.Wrap(err, "failed to query SCIM directory")
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, nil
	}

	var out listResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return nil, resp.StatusCode, errors.Wrap(err, "failed to decode SCIM response")
	}

	return &out, resp.StatusCode, nil
}

func (d *Directory) readBearerToken() (string, error) {
	if d.bearerTokenFile != "" {
		f, err := os.Open(d.bearerTokenFile)
		if err != nil {
			return "", errors.Wrap(err, "failed to open SCIM bearer token file")
		}
		defer f.Close() //nolint:errcheck
		data, err := io.ReadAll(io.LimitReader(f, maxTokenFileBytes))
		if err != nil {
			return "", errors.Wrap(err, "failed to read SCIM bearer token file")
		}
		return strings.TrimSpace(string(data)), nil
	}
	return d.bearerToken, nil
}

func toGraphUser(res resource) *graph.User {
	email := extractEmail(res)
	if email == "" {
		return nil
	}

	userID := strings.TrimSpace(res.ID)
	if userID == "" {
		userID = email
	}

	u := &graph.User{
		UserID: userID,
		Email:  email,
	}
	if res.Name != nil {
		if g := strings.TrimSpace(res.Name.GivenName); g != "" {
			u.FirstName = &g
		}
		if f := strings.TrimSpace(res.Name.FamilyName); f != "" {
			u.LastName = &f
		}
	}
	return u
}

func extractEmail(res resource) string {
	for _, e := range res.Emails {
		if e.Primary && strings.TrimSpace(e.Value) != "" {
			return strings.TrimSpace(e.Value)
		}
	}
	for _, e := range res.Emails {
		if strings.TrimSpace(e.Value) != "" {
			return strings.TrimSpace(e.Value)
		}
	}
	if u := strings.TrimSpace(res.UserName); strings.Contains(u, "@") {
		return u
	}
	return ""
}

func escapeSCIMFilterValue(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	return v
}

func copyUser(u *graph.User) *graph.User {
	if u == nil {
		return nil
	}
	cp := *u
	if u.FirstName != nil {
		v := *u.FirstName
		cp.FirstName = &v
	}
	if u.LastName != nil {
		v := *u.LastName
		cp.LastName = &v
	}
	return &cp
}

func sanitizeEmail(email string) string {
	if len(email) <= 3 {
		return email
	}
	return email[:3] + "***"
}
