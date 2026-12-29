// Package oidc implements a hardened JWT/JWKS contract.AuthVerifier and host.Component.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/golang-jwt/jwt/v5"
)

const (
	defaultName                  = "oidc"
	defaultHTTPTimeout           = 5 * time.Second
	defaultRefreshCooldown       = 10 * time.Second
	defaultNegCacheTTL           = 30 * time.Second
	defaultNegCacheSize          = 1024
	maxJWKSBytes           int64 = 1 << 20
	maxRawTokenBytes             = 16 << 10
	minHS256Secret               = 32
	minRSABits                   = 2048
	maxRSABits                   = 8192
	maxRSAExp                    = (1 << 31) - 1
)

var (
	errRefreshCooldown = errors.New("oidc: jwks refresh cooldown active")
	errInvalidToken    = contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "invalid token")
)

var _ host.Component = (*Verifier)(nil)

// Option configures an OIDC/JWT Verifier.
type Option func(*config) error

type keyEntry struct {
	alg string
	key crypto.PublicKey
}

type config struct {
	name              string
	issuer            string
	audience          string
	jwksURL           string
	allowInsecureHTTP bool
	httpTimeout       time.Duration
	refreshInterval   time.Duration
	refreshCooldown   time.Duration
	negCacheTTL       time.Duration
	negCacheSize      int
	leeway            time.Duration
	hs256Secret       []byte
	staticKeys        map[string]keyEntry
	claimsMapper      func(jwt.MapClaims) (contract.Principal, error)
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("oidc: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithIssuer(iss string) Option {
	return func(c *config) error {
		if iss == "" {
			return errors.New("oidc: issuer must be non-empty")
		}
		c.issuer = iss
		return nil
	}
}

func WithAudience(aud string) Option {
	return func(c *config) error {
		if aud == "" {
			return errors.New("oidc: audience must be non-empty")
		}
		c.audience = aud
		return nil
	}
}

func WithJWKSURL(rawURL string) Option {
	return func(c *config) error {
		if rawURL == "" {
			return errors.New("oidc: jwks URL must be non-empty")
		}
		c.jwksURL = rawURL
		return nil
	}
}

func WithAllowInsecureHTTP(allow bool) Option {
	return func(c *config) error {
		c.allowInsecureHTTP = allow
		return nil
	}
}

func WithHTTPTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("oidc: http timeout must be positive")
		}
		c.httpTimeout = d
		return nil
	}
}

func WithRefreshInterval(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return errors.New("oidc: refresh interval must be >= 0")
		}
		c.refreshInterval = d
		return nil
	}
}

func WithRefreshCooldown(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return errors.New("oidc: refresh cooldown must be >= 0")
		}
		c.refreshCooldown = d
		return nil
	}
}

func WithNegCacheTTL(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("oidc: negative cache TTL must be positive")
		}
		c.negCacheTTL = d
		return nil
	}
}

func WithNegCacheSize(n int) Option {
	return func(c *config) error {
		if n <= 0 {
			return errors.New("oidc: negative cache size must be positive")
		}
		c.negCacheSize = n
		return nil
	}
}

func WithLeeway(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return errors.New("oidc: leeway must be >= 0")
		}
		c.leeway = d
		return nil
	}
}

// WithHS256Secret configures symmetric HS256 verification (secret must be >= 32 bytes).
// Cannot be combined with static asymmetric keys or JWKS.
func WithHS256Secret(secret []byte) Option {
	return func(c *config) error {
		if len(secret) < minHS256Secret {
			return fmt.Errorf("oidc: HS256 secret must be at least %d bytes", minHS256Secret)
		}
		c.hs256Secret = slices.Clone(secret)
		return nil
	}
}

// WithStaticKey registers an asymmetric verification key bound to kid and alg.
func WithStaticKey(kid, alg string, pub crypto.PublicKey) Option {
	return func(c *config) error {
		if !isAsymmetricAlg(alg) {
			return fmt.Errorf("oidc: unsupported asymmetric algorithm %q", alg)
		}
		if err := validatePublicKeyForAlg(alg, pub); err != nil {
			return err
		}
		if c.staticKeys == nil {
			c.staticKeys = map[string]keyEntry{}
		}
		if _, exists := c.staticKeys[kid]; exists {
			return fmt.Errorf("oidc: duplicate static key id %q", kid)
		}
		c.staticKeys[kid] = keyEntry{alg: alg, key: pub}
		return nil
	}
}

// WithClaimsMapper overrides how validated JWT claims map to contract.Principal.
func WithClaimsMapper(fn func(jwt.MapClaims) (contract.Principal, error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("oidc: claims mapper must not be nil")
		}
		c.claimsMapper = fn
		return nil
	}
}

// Verifier validates JWT bearer tokens against HS256, static asymmetric keys, or a JWKS endpoint.
type Verifier struct {
	name            string
	issuer          string
	audience        string
	jwksURL         string
	httpClient      *http.Client
	refreshInterval time.Duration
	refreshCooldown time.Duration
	negCacheTTL     time.Duration
	negCacheSize    int
	leeway          time.Duration
	hs256Secret     []byte
	symmetric       bool
	allowedAlgs     []string
	staticKeys      map[string]keyEntry
	claimsMapper    func(jwt.MapClaims) (contract.Principal, error)

	mu                 sync.Mutex
	keys               map[string]keyEntry
	negCache           map[string]time.Time
	inflight           *refresh
	lastRefresh        time.Time
	lastUnknownRefresh time.Time

	lifeMu   sync.Mutex
	stopped  bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	stopOnce sync.Once
}

// NewVerifier creates a hardened JWT/JWKS Verifier implementing contract.AuthVerifier and host.Component.
func NewVerifier(opts ...Option) (*Verifier, error) {
	cfg := &config{
		name:            defaultName,
		httpTimeout:     defaultHTTPTimeout,
		refreshCooldown: defaultRefreshCooldown,
		negCacheTTL:     defaultNegCacheTTL,
		negCacheSize:    defaultNegCacheSize,
		claimsMapper:    defaultClaimsMapper,
	}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("oidc: option[%d] is nil", i)
		}
		if err := opt(cfg); err != nil {
			return nil, err
		}
	}

	hasSym := len(cfg.hs256Secret) > 0
	hasAsym := len(cfg.staticKeys) > 0 || cfg.jwksURL != ""
	if hasSym && hasAsym {
		return nil, errors.New("oidc: cannot mix symmetric HS256 with asymmetric keys or JWKS")
	}
	if !hasSym && !hasAsym {
		return nil, errors.New("oidc: configure HS256 secret, static keys, or JWKS URL")
	}

	if cfg.jwksURL != "" {
		u, err := url.Parse(cfg.jwksURL)
		if err != nil || u.Host == "" {
			return nil, errors.New("oidc: invalid jwks URL")
		}
		if u.Scheme != "https" && !(cfg.allowInsecureHTTP && u.Scheme == "http") {
			return nil, errors.New("oidc: jwks URL must use https")
		}
	}

	var allowed []string
	if hasSym {
		allowed = []string{"HS256"}
	} else {
		allowed = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "PS256", "EdDSA"}
	}

	staticKeys := maps.Clone(cfg.staticKeys)
	keys := make(map[string]keyEntry, len(staticKeys))
	maps.Copy(keys, staticKeys)

	return &Verifier{
		name:            cfg.name,
		issuer:          cfg.issuer,
		audience:        cfg.audience,
		jwksURL:         cfg.jwksURL,
		httpClient:      &http.Client{Timeout: cfg.httpTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		refreshInterval: cfg.refreshInterval,
		refreshCooldown: cfg.refreshCooldown,
		negCacheTTL:     cfg.negCacheTTL,
		negCacheSize:    cfg.negCacheSize,
		leeway:          cfg.leeway,
		hs256Secret:     cfg.hs256Secret,
		symmetric:       hasSym,
		allowedAlgs:     allowed,
		staticKeys:      staticKeys,
		claimsMapper:    cfg.claimsMapper,
		keys:            keys,
		negCache:        map[string]time.Time{},
	}, nil
}

func (v *Verifier) Name() string { return v.name }

// OnStart fetches the initial JWKS snapshot (if configured) and starts periodic refresh.
func (v *Verifier) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("oidc: OnStart requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	v.lifeMu.Lock()
	if v.stopped {
		v.lifeMu.Unlock()
		return errors.New("oidc: verifier stopped")
	}
	v.lifeMu.Unlock()
	if v.jwksURL == "" {
		return nil
	}
	if err := v.refreshJWKS(ctx, true); err != nil {
		return err
	}
	if v.refreshInterval <= 0 {
		return nil
	}
	v.lifeMu.Lock()
	defer v.lifeMu.Unlock()
	if v.stopped {
		return errors.New("oidc: verifier stopped")
	}
	if v.cancel != nil {
		return nil
	}
	bgCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	v.cancel = cancel
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer func() {
			if recover() != nil {
				slog.ErrorContext(bgCtx, "oidc: periodic JWKS refresh panicked")
			}
		}()
		t := time.NewTicker(v.refreshInterval)
		defer t.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-t.C:
				_ = v.refreshJWKS(bgCtx, true)
			}
		}
	}()
	return nil
}

// OnStop stops the background JWKS refresh goroutine and waits for exit bounded by ctx.
func (v *Verifier) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("oidc: OnStop requires non-nil context")
	}
	v.stopOnce.Do(func() {
		v.lifeMu.Lock()
		v.stopped = true
		cancel := v.cancel
		v.cancel = nil
		v.mu.Lock()
		active := v.inflight
		v.mu.Unlock()
		v.lifeMu.Unlock()
		if cancel != nil {
			cancel()
		}
		if active != nil {
			active.cancel()
		}
	})
	done := make(chan struct{})
	go func() {
		v.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		v.mu.Lock()
		active := v.inflight
		v.mu.Unlock()
		if active != nil {
			active.cancel()
			select {
			case <-active.done:
				active.wg.Wait()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Verify extracts and validates a Bearer JWT from r and returns the authenticated Principal.
func (v *Verifier) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	if r == nil {
		return contract.Principal{}, errInvalidToken
	}
	return v.Authenticate(ctx, contract.Credentials{Metadata: map[string][]string{"authorization": r.Header.Values("Authorization")}})
}

// Authenticate validates bearer JWT credentials and returns the authenticated Principal.
func (v *Verifier) Authenticate(ctx context.Context, c contract.Credentials) (contract.Principal, error) {
	if ctx == nil {
		return contract.Principal{}, errInvalidToken
	}
	if err := ctx.Err(); err != nil {
		return contract.Principal{}, err
	}
	rawTok, ok := c.Token, c.Scheme == "" || strings.EqualFold(c.Scheme, "bearer")
	if h := c.Get("authorization"); h != "" && ok {
		rawTok, ok = extractBearer(h)
	}
	if !ok || len(rawTok) > maxRawTokenBytes || !hasCanonicalBase64Segments(rawTok) {
		return contract.Principal{}, errInvalidToken
	}
	parserOpts := []jwt.ParserOption{
		jwt.WithValidMethods(v.allowedAlgs),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(v.leeway),
	}
	if v.issuer != "" {
		parserOpts = append(parserOpts, jwt.WithIssuer(v.issuer))
	}
	if v.audience != "" {
		parserOpts = append(parserOpts, jwt.WithAudience(v.audience))
	}

	claims := jwt.MapClaims{}
	tok, err := jwt.ParseWithClaims(rawTok, claims, func(t *jwt.Token) (any, error) {
		return v.resolveKey(ctx, t)
	}, parserOpts...)
	if err != nil || tok == nil || !tok.Valid {
		return contract.Principal{}, errInvalidToken
	}
	if !hasSafeTimestampClaims(claims, time.Now().Add(v.leeway).Unix()) {
		return contract.Principal{}, errInvalidToken
	}
	p, err := v.claimsMapper(claims)
	if err != nil {
		return contract.Principal{}, errInvalidToken
	}
	return p, nil
}

func (v *Verifier) resolveKey(ctx context.Context, t *jwt.Token) (any, error) {
	alg := t.Method.Alg()
	if v.symmetric {
		if alg != "HS256" {
			return nil, errInvalidToken
		}
		return v.hs256Secret, nil
	}
	if !isAsymmetricAlg(alg) {
		return nil, errInvalidToken
	}
	var kid string
	if raw, exists := t.Header["kid"]; exists {
		s, ok := raw.(string)
		if !ok {
			return nil, errInvalidToken
		}
		kid = s
	}
	if entry, ok := v.lookupKey(kid, alg); ok {
		return entry.key, nil
	}
	if v.jwksURL == "" || kid == "" {
		return nil, errInvalidToken
	}
	if v.isNegCached(kid, time.Now()) {
		return nil, errInvalidToken
	}
	if err := v.refreshJWKS(ctx, false); err != nil {
		return nil, errInvalidToken
	}
	if entry, ok := v.lookupKey(kid, alg); ok {
		return entry.key, nil
	}
	v.addNegCache(kid, time.Now())
	return nil, errInvalidToken
}

func (v *Verifier) lookupKey(kid, alg string) (keyEntry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if kid != "" {
		e, ok := v.keys[kid]
		if ok && keyMatchesAlg(e, alg) {
			return e, true
		}
		return keyEntry{}, false
	}
	if e, ok := v.keys[""]; ok {
		if keyMatchesAlg(e, alg) {
			return e, true
		}
		return keyEntry{}, false
	}
	// Allow un-kidded token only when unambiguously matched by a single key.
	var found keyEntry
	var count int
	for _, e := range v.keys {
		if keyMatchesAlg(e, alg) {
			found = e
			count++
		}
	}
	if count == 1 {
		return found, true
	}
	return keyEntry{}, false
}

func (v *Verifier) isNegCached(kid string, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	exp, ok := v.negCache[kid]
	if !ok {
		return false
	}
	if now.Before(exp) {
		return true
	}
	delete(v.negCache, kid)
	return false
}

func (v *Verifier) addNegCache(kid string, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, exp := range v.negCache {
		if !now.Before(exp) {
			delete(v.negCache, k)
		}
	}
	if len(v.negCache) >= v.negCacheSize {
		var oldestKey string
		var oldestExp time.Time
		for k, exp := range v.negCache {
			if oldestKey == "" || exp.Before(oldestExp) {
				oldestKey, oldestExp = k, exp
			}
		}
		if oldestKey != "" {
			delete(v.negCache, oldestKey)
		}
	}
	v.negCache[kid] = now.Add(v.negCacheTTL)
}

// A shared refresh outlives a canceled token lookup, but never its own deadline.
type refresh struct {
	wg     sync.WaitGroup
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

func (v *Verifier) refreshJWKS(ctx context.Context, force bool) error {
	v.lifeMu.Lock()
	if v.stopped {
		v.lifeMu.Unlock()
		return errors.New("oidc: verifier stopped")
	}
	v.mu.Lock()
	job := v.inflight
	if job == nil {
		now := time.Now()
		if !force && !v.lastUnknownRefresh.IsZero() && now.Sub(v.lastUnknownRefresh) < v.refreshCooldown {
			v.mu.Unlock()
			v.lifeMu.Unlock()
			return errRefreshCooldown
		}
		parent := ctx
		if !force {
			parent = context.WithoutCancel(ctx)
			v.lastUnknownRefresh = now
		} else {
			v.lastRefresh = now
		}
		fetchCtx, cancel := context.WithTimeout(parent, v.httpClient.Timeout)
		job = &refresh{done: make(chan struct{}), cancel: cancel}
		v.inflight = job
		job.wg.Go(func() {
			defer cancel()
			defer func() {
				if recover() != nil {
					job.err = errors.New("oidc: JWKS fetch panic")
				}
				v.mu.Lock()
				v.inflight = nil
				close(job.done)
				v.mu.Unlock()
			}()
			keys, err := v.fetchJWKS(fetchCtx)
			if err != nil {
				job.err = err
				return
			}
			// Immutable static keys always take precedence over remote JWKS.
			maps.Copy(keys, v.staticKeys)
			v.mu.Lock()
			defer v.mu.Unlock()
			v.keys = keys
			// Clear negative cache entries that are now present in the refreshed key set.
			for kid := range keys {
				delete(v.negCache, kid)
			}
		})
	}
	v.mu.Unlock()
	v.lifeMu.Unlock()

	select {
	case <-job.done:
		job.wg.Wait()
		return job.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type jwksDoc struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func sanitizeURLError(err error) error {
	recorded := err
	for {
		urlErr, ok := errors.AsType[*url.Error](recorded)
		if !ok || urlErr == nil {
			return recorded
		}
		if urlErr.Err == nil {
			return errors.New("http request failed")
		}
		recorded = urlErr.Err
	}
}

func (v *Verifier) fetchJWKS(ctx context.Context) (map[string]keyEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("oidc: build jwks request: %w", sanitizeURLError(err))
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: fetch jwks: %w", sanitizeURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc: jwks endpoint returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, fmt.Errorf("oidc: read jwks: %w", err)
	}
	if int64(len(body)) > maxJWKSBytes {
		return nil, errors.New("oidc: jwks payload too large")
	}
	var doc jwksDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("oidc: decode jwks: %w", err)
	}
	keys := make(map[string]keyEntry, len(doc.Keys))
	keyless := 0
	for _, j := range doc.Keys {
		entry, ok := parseJWK(j)
		if !ok {
			continue
		}
		if j.Kid != "" {
			if _, dup := keys[j.Kid]; dup {
				return nil, fmt.Errorf("oidc: jwks contains duplicate kid %q", j.Kid)
			}
			keys[j.Kid] = entry
			continue
		}
		keyless++
		if keyless > 1 {
			return nil, errors.New("oidc: jwks contains multiple keyless signing keys")
		}
		keys[""] = entry
	}
	if len(keys) == 0 {
		return nil, errors.New("oidc: jwks contains no usable signing keys")
	}
	return keys, nil
}

func parseJWK(j jwk) (keyEntry, bool) {
	if j.Use != "" && j.Use != "sig" {
		return keyEntry{}, false
	}
	if j.Alg != "" && !isAsymmetricAlg(j.Alg) {
		return keyEntry{}, false
	}
	switch j.Kty {
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(j.N)
		if err != nil || len(nb) == 0 {
			return keyEntry{}, false
		}
		for len(nb) > 1 && nb[0] == 0 {
			nb = nb[1:]
		}
		if len(nb) > maxRSABits/8 {
			return keyEntry{}, false
		}
		eb, err := base64.RawURLEncoding.DecodeString(j.E)
		if err != nil || len(eb) == 0 || len(eb) > 4 {
			return keyEntry{}, false
		}
		var eVal uint64
		for _, b := range eb {
			eVal = (eVal << 8) | uint64(b)
		}
		if eVal > maxRSAExp {
			return keyEntry{}, false
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(eVal)}
		if validateRSA(pub) != nil {
			return keyEntry{}, false
		}
		if j.Alg != "" && !isRSAAlg(j.Alg) {
			return keyEntry{}, false
		}
		return keyEntry{alg: j.Alg, key: pub}, true
	case "EC":
		var curve elliptic.Curve
		switch j.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		default:
			return keyEntry{}, false
		}
		size := (curve.Params().BitSize + 7) / 8
		xb, xerr := base64.RawURLEncoding.DecodeString(j.X)
		yb, yerr := base64.RawURLEncoding.DecodeString(j.Y)
		if xerr != nil || yerr != nil || len(xb) != size || len(yb) != size {
			return keyEntry{}, false
		}
		uncompressed := make([]byte, 1+2*size)
		uncompressed[0] = 0x04
		copy(uncompressed[1:1+size], xb)
		copy(uncompressed[1+size:], yb)
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
		if err != nil {
			return keyEntry{}, false
		}
		if j.Alg != "" && ((j.Crv == "P-256" && j.Alg != "ES256") || (j.Crv == "P-384" && j.Alg != "ES384")) {
			return keyEntry{}, false
		}
		return keyEntry{alg: j.Alg, key: pub}, true
	case "OKP":
		if j.Crv != "Ed25519" {
			return keyEntry{}, false
		}
		if j.Alg != "" && j.Alg != "EdDSA" {
			return keyEntry{}, false
		}
		xb, err := base64.RawURLEncoding.DecodeString(j.X)
		if err != nil || len(xb) != ed25519.PublicKeySize {
			return keyEntry{}, false
		}
		return keyEntry{alg: j.Alg, key: ed25519.PublicKey(xb)}, true
	default:
		return keyEntry{}, false
	}
}

func isAsymmetricAlg(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "ES256", "ES384", "PS256", "EdDSA":
		return true
	default:
		return false
	}
}

func isRSAAlg(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "PS256":
		return true
	default:
		return false
	}
}

func validateRSA(pub *rsa.PublicKey) error {
	if pub == nil || pub.N == nil {
		return errors.New("oidc: nil RSA public key")
	}
	if pub.N.BitLen() < minRSABits || pub.N.BitLen() > maxRSABits {
		return fmt.Errorf("oidc: RSA modulus must be between %d and %d bits", minRSABits, maxRSABits)
	}
	if pub.N.Bit(0) == 0 {
		return errors.New("oidc: RSA modulus must be odd")
	}
	if pub.E < 3 || pub.E > maxRSAExp || pub.E%2 == 0 {
		return fmt.Errorf("oidc: RSA exponent must be odd and in [3, %d]", maxRSAExp)
	}
	return nil
}

func validatePublicKeyForAlg(alg string, pub crypto.PublicKey) error {
	switch alg {
	case "RS256", "RS384", "RS512", "PS256":
		rk, ok := pub.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("oidc: algorithm %s requires *rsa.PublicKey", alg)
		}
		return validateRSA(rk)
	case "ES256":
		ek, ok := pub.(*ecdsa.PublicKey)
		if !ok || ek == nil || ek.Curve != elliptic.P256() {
			return errors.New("oidc: ES256 requires P-256 *ecdsa.PublicKey")
		}
		if _, err := ek.ECDH(); err != nil {
			return errors.New("oidc: invalid ES256 public key point")
		}
		return nil
	case "ES384":
		ek, ok := pub.(*ecdsa.PublicKey)
		if !ok || ek == nil || ek.Curve != elliptic.P384() {
			return errors.New("oidc: ES384 requires P-384 *ecdsa.PublicKey")
		}
		if _, err := ek.ECDH(); err != nil {
			return errors.New("oidc: invalid ES384 public key point")
		}
		return nil
	case "EdDSA":
		ed, ok := pub.(ed25519.PublicKey)
		if !ok || len(ed) != ed25519.PublicKeySize {
			return errors.New("oidc: EdDSA requires 32-byte ed25519.PublicKey")
		}
		return nil
	default:
		return fmt.Errorf("oidc: unsupported algorithm %q", alg)
	}
}

func keyMatchesAlg(e keyEntry, alg string) bool {
	if e.alg != "" {
		return e.alg == alg
	}
	switch k := e.key.(type) {
	case *rsa.PublicKey:
		return isRSAAlg(alg)
	case *ecdsa.PublicKey:
		return (alg == "ES256" && k.Curve == elliptic.P256()) || (alg == "ES384" && k.Curve == elliptic.P384())
	case ed25519.PublicKey:
		return alg == "EdDSA"
	default:
		return false
	}
}

func extractBearer(hdr string) (string, bool) {
	if len(hdr) < 8 || !strings.EqualFold(hdr[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(hdr[7:])
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return "", false
	}
	return tok, true
}

func hasCanonicalBase64Segments(rawTok string) bool {
	parts := strings.Split(rawTok, ".")
	if len(parts) != 3 {
		return false
	}
	strict := base64.RawURLEncoding.Strict()
	for _, part := range parts {
		if _, err := strict.DecodeString(part); err != nil {
			return false
		}
	}
	return true
}

func safeClaimUnix(raw any) (int64, bool) {
	const maxSafeInt = float64(1 << 53)
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case json.Number:
		var err error
		if f, err = v.Float64(); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f >= maxSafeInt {
		return 0, false
	}
	return int64(f), true
}

func hasSafeTimestampClaims(claims jwt.MapClaims, nowWithLeeway int64) bool {
	expRaw, ok := claims["exp"]
	if !ok {
		return false
	}
	exp, ok := safeClaimUnix(expRaw)
	if !ok || exp <= 0 {
		return false
	}
	if nbfRaw, exists := claims["nbf"]; exists {
		nbf, ok := safeClaimUnix(nbfRaw)
		if !ok || nowWithLeeway < nbf {
			return false
		}
	}
	return true
}

func defaultClaimsMapper(claims jwt.MapClaims) (contract.Principal, error) {
	p := contract.Principal{Claims: map[string]any(claims)}
	if sub, ok := claims["sub"].(string); ok {
		p.Subject = sub
	}
	if t, ok := claims["tenant_id"].(string); ok {
		p.Tenant = t
	} else if t, ok := claims["tid"].(string); ok {
		p.Tenant = t
	}
	p.Roles = stringSlice(claims["roles"])
	perms := stringSlice(claims["perms"])
	if len(perms) == 0 {
		perms = stringSlice(claims["permissions"])
	}
	if len(perms) > 0 {
		p.Perms = make(map[string]struct{}, len(perms))
		for _, perm := range perms {
			p.Perms[perm] = struct{}{}
		}
	}
	return p, nil
}

func stringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		return slices.Clone(tv)
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
