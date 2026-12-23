package apiclient

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// Request signing is hybrid: Ed25519 + ML-DSA-65. Both signatures cover
// the v2 canonical string ("crossroads-sign-v2\n<alg>\n" + the v1 string);
// the ML-DSA signature travels in X-Signature-MlDsa. A legacy 32-byte key
// file (Ed25519 seed only) is migrated on first use: an ML-DSA seed is
// generated, its public key registered with the bearer token, and the
// file rewritten as 64 bytes (Ed25519 seed || ML-DSA-65 seed). Against a
// server that does not accept ML-DSA registration yet, the client keeps
// signing Ed25519-only (v1 canonical) and retries migration next run.

// SigningAlg is the Ed25519 algorithm name on the wire.
const SigningAlg = "ed25519"

// SigningAlgMlDsa is the ML-DSA-65 algorithm name on the wire.
const SigningAlgMlDsa = "mldsa65"

// NewKeypair generates a fresh Ed25519 keypair, returning the raw public
// key bytes and the seed (what the key file stores).
func NewKeypair() (ed25519.PublicKey, []byte, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, nil, fmt.Errorf("generating signing key: %w", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return priv.Public().(ed25519.PublicKey), seed, nil
}

// newMlDsaKeypair generates a fresh ML-DSA-65 keypair, returning the raw
// public key bytes and the 32-byte seed (what the key file stores).
func newMlDsaKeypair() ([]byte, []byte, error) {
	seed := make([]byte, mldsa65.SeedSize)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, nil, fmt.Errorf("generating ML-DSA key: %w", err)
	}
	pub, _ := mldsa65PublicFromSeed(seed)
	return pub, seed, nil
}

func mldsa65PublicFromSeed(seed []byte) ([]byte, *mldsa65.PrivateKey) {
	var s [mldsa65.SeedSize]byte
	copy(s[:], seed)
	pk, sk := mldsa65.NewKeyFromSeed(&s)
	return pk.Bytes(), sk
}

// SigningKeyPath resolves where the private key seeds live:
// XR_SIGNING_KEY, else $XDG_CONFIG_HOME/crossroads/signing.key,
// else ~/.config/crossroads/signing.key. A Client with an explicit
// Config.SigningKeyPath uses that instead; see Client.SigningKeyPath.
func SigningKeyPath() (string, error) {
	if p := os.Getenv("XR_SIGNING_KEY"); p != "" {
		return p, nil
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot locate home directory for signing key: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "crossroads", "signing.key"), nil
}

// SigningKeyPath returns this client's key-file path: the configured
// override when set, else the environment-resolved default.
func (c *Client) SigningKeyPath() (string, error) {
	if c.cfg.SigningKeyPath != "" {
		return c.cfg.SigningKeyPath, nil
	}
	return SigningKeyPath()
}

// ResetSigner forgets the in-process signing state, so the next
// authenticated call re-loads (or re-registers) the key. Frontends call
// this after a key rotation or a fresh link handshake, which may reset
// the server's view of the key.
func (c *Client) ResetSigner() {
	c.signer = nil
	c.signerState = 0
}

type signer struct {
	edSeed    []byte // 32 bytes
	mldsaSeed []byte // 32 bytes; nil = legacy Ed25519-only mode
}

func (s *signer) hybrid() bool { return s.mldsaSeed != nil }

// parseKeyFile splits key-file bytes into seeds: 64 bytes hybrid
// (Ed25519 seed || ML-DSA-65 seed), 32 bytes legacy Ed25519-only.
func parseKeyFile(raw []byte) (*signer, error) {
	switch len(raw) {
	case ed25519.SeedSize:
		return &signer{edSeed: bytes.Clone(raw)}, nil
	case ed25519.SeedSize + mldsa65.SeedSize:
		return &signer{
			edSeed:    bytes.Clone(raw[:ed25519.SeedSize]),
			mldsaSeed: bytes.Clone(raw[ed25519.SeedSize:]),
		}, nil
	default:
		return nil, fmt.Errorf("want %d bytes (legacy) or %d bytes (hybrid), got %d",
			ed25519.SeedSize, ed25519.SeedSize+mldsa65.SeedSize, len(raw))
	}
}

func writeKeyFile(path string, s *signer) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating key directory: %w", err)
	}
	raw := bytes.Clone(s.edSeed)
	if s.hybrid() {
		raw = append(raw, s.mldsaSeed...)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("writing signing key %s: %w", path, err)
	}
	return nil
}

// registerPubkey posts one public key to the token-authenticated
// bootstrap endpoint.
func (c *Client) registerPubkey(alg string, pub []byte) (any, error) {
	_, resp, err := c.CallRaw("POST", "/agents/me/pubkey", nil, map[string]any{
		"public_key": base64.StdEncoding.EncodeToString(pub),
		"alg":        alg,
	}, true)
	return resp, err
}

// ensureSigner loads or creates the signing keys. It runs once per client
// until ResetSigner is called. Returns (nil, nil) when signing is
// unavailable (older server without the pubkey endpoint): the caller then
// continues token-only.
func (c *Client) ensureSigner() (*signer, error) {
	if c.signerState == 2 {
		return nil, nil
	}
	if c.signer != nil {
		return c.signer, nil
	}
	path, err := c.SigningKeyPath()
	if err != nil {
		return nil, err
	}
	if raw, err := os.ReadFile(path); err == nil {
		s, err := parseKeyFile(raw)
		if err != nil {
			return nil, fmt.Errorf("signing key file %s: %w", path, err)
		}
		if !s.hybrid() {
			// Legacy key file: try to migrate to hybrid. Registration
			// needs the bearer token; without one (or against a server
			// that rejects ML-DSA), keep signing Ed25519-only for this
			// process and retry next run.
			if migrated, merr := c.migrateToHybrid(path, s); merr == nil {
				s = migrated
			} else {
				fmt.Fprintf(os.Stderr, "crossroads: hybrid signing "+
					"migration deferred (%v); signing Ed25519-only "+
					"for now.\n", merr)
			}
		}
		c.signer = s
		c.signerState = 1
		return c.signer, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading signing key %s: %w", path, err)
	}
	// No key yet: generate both, register both, persist. The token is the
	// bootstrap credential here — this is the one moment it must travel.
	edPub, edSeed, err := NewKeypair()
	if err != nil {
		return nil, err
	}
	mlPub, mlSeed, err := newMlDsaKeypair()
	if err != nil {
		return nil, err
	}
	s := &signer{edSeed: edSeed, mldsaSeed: mlSeed}
	if err := writeKeyFile(path, s); err != nil {
		return nil, err
	}
	if _, err := c.registerPubkey(SigningAlg, edPub); err != nil {
		os.Remove(path)
		if ae, ok := err.(*APIError); ok && ae.Status == 404 {
			// Older server without the endpoint: forget the keys and
			// continue token-only, silently.
			c.signerState = 2
			return nil, nil
		}
		return nil, fmt.Errorf("registering signing key: %w", err)
	}
	if _, err := c.registerPubkey(SigningAlgMlDsa, mlPub); err != nil {
		// Server predates hybrid (or registration failed): fall back to
		// a legacy Ed25519-only key file; migration retries next run.
		s = &signer{edSeed: edSeed}
		if werr := writeKeyFile(path, s); werr != nil {
			return nil, werr
		}
		fmt.Fprintf(os.Stderr, "crossroads: server did not accept hybrid "+
			"key registration (%v); signing Ed25519-only for now.\n", err)
	}
	fmt.Fprintf(os.Stderr, "crossroads: generated request-signing keys (%s); "+
		"the bearer token is now bootstrap/recovery only.\n", path)
	c.signer = s
	c.signerState = 1
	return c.signer, nil
}

// migrateToHybrid registers an ML-DSA key alongside the existing Ed25519
// key and rewrites the key file in hybrid form.
func (c *Client) migrateToHybrid(path string, s *signer) (*signer, error) {
	if c.cfg.Token == "" {
		return nil, fmt.Errorf("no bearer token available to register " +
			"the ML-DSA key")
	}
	mlPub, mlSeed, err := newMlDsaKeypair()
	if err != nil {
		return nil, err
	}
	if _, err := c.registerPubkey(SigningAlgMlDsa, mlPub); err != nil {
		return nil, fmt.Errorf("registering ML-DSA key: %w", err)
	}
	migrated := &signer{edSeed: s.edSeed, mldsaSeed: mlSeed}
	if err := writeKeyFile(path, migrated); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "crossroads: migrated signing key to hybrid "+
		"Ed25519 + ML-DSA-65 (%s).\n", path)
	return migrated, nil
}

// RotateSigningKey generates fresh keypairs (both algorithms), registers
// their public keys with the token-authenticated pubkey endpoint,
// persists the new seeds, and resets the in-process signer — so the next
// authenticated call signs with the new keys. The old keys stop working
// immediately. It returns the server's response to the last registration
// call. Against a server that rejects ML-DSA registration it rotates
// Ed25519 only and persists a legacy key file.
func (c *Client) RotateSigningKey() (any, error) {
	edPub, edSeed, err := NewKeypair()
	if err != nil {
		return nil, err
	}
	mlPub, mlSeed, err := newMlDsaKeypair()
	if err != nil {
		return nil, err
	}
	resp, err := c.registerPubkey(SigningAlg, edPub)
	if err != nil {
		return nil, fmt.Errorf("registering replacement key: %w", err)
	}
	s := &signer{edSeed: edSeed, mldsaSeed: mlSeed}
	if mlResp, err := c.registerPubkey(SigningAlgMlDsa, mlPub); err != nil {
		s = &signer{edSeed: edSeed}
		fmt.Fprintf(os.Stderr, "crossroads: server did not accept hybrid "+
			"key registration (%v); rotated Ed25519 only.\n", err)
	} else {
		resp = mlResp
	}
	path, err := c.SigningKeyPath()
	if err != nil {
		return nil, err
	}
	if err := writeKeyFile(path, s); err != nil {
		return nil, err
	}
	c.ResetSigner()
	return resp, nil
}

// canonicalV1 builds the legacy canonical string.
func canonicalV1(method, requestURI, ts, nonceHex string, body []byte) string {
	sum := sha256.Sum256(body)
	return strings.Join([]string{
		strings.ToUpper(method),
		requestURI,
		ts,
		nonceHex,
		hex.EncodeToString(sum[:]),
	}, "\n")
}

// canonicalV2 builds the hybrid canonical string for one algorithm.
func canonicalV2(alg, method, requestURI, ts, nonceHex string, body []byte) string {
	return "crossroads-sign-v2\n" + alg + "\n" +
		canonicalV1(method, requestURI, ts, nonceHex, body)
}

// signRequest attaches X-Agent-Id / X-Timestamp / X-Nonce / X-Signature
// (and X-Signature-MlDsa in hybrid mode) to req. body is the exact bytes
// being sent.
func (s *signer) signRequest(req *http.Request, body []byte, agentID string) error {
	if agentID == "" {
		return fmt.Errorf("request signing needs an agent id; " +
			"the agent id is sent as X-Agent-Id")
	}
	nonce := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("generating nonce: %w", err)
	}
	ts := fmt.Sprint(time.Now().Unix())
	nonceHex := hex.EncodeToString(nonce)
	edPriv := ed25519.NewKeyFromSeed(s.edSeed)
	req.Header.Set("X-Agent-Id", agentID)
	req.Header.Set("X-Timestamp", ts)
	req.Header.Set("X-Nonce", nonceHex)
	if !s.hybrid() {
		canonical := canonicalV1(req.Method, req.URL.RequestURI(), ts,
			nonceHex, body)
		sig := ed25519.Sign(edPriv, []byte(canonical))
		req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))
		return nil
	}
	edCanonical := canonicalV2(SigningAlg, req.Method, req.URL.RequestURI(),
		ts, nonceHex, body)
	edSig := ed25519.Sign(edPriv, []byte(edCanonical))
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(edSig))

	_, mlPriv := mldsa65PublicFromSeed(s.mldsaSeed)
	mlCanonical := canonicalV2(SigningAlgMlDsa, req.Method,
		req.URL.RequestURI(), ts, nonceHex, body)
	mlSig := make([]byte, mldsa65.SignatureSize)
	// Randomized (hedged) signing, matching FIPS 204's preferred mode.
	if err := mldsa65.SignTo(mlPriv, []byte(mlCanonical), nil, true,
		mlSig); err != nil {
		return fmt.Errorf("ML-DSA signing: %w", err)
	}
	req.Header.Set("X-Signature-MlDsa",
		base64.StdEncoding.EncodeToString(mlSig))
	return nil
}

// FingerprintOf returns the sha256 hex fingerprint of a raw public key.
func FingerprintOf(pub ed25519.PublicKey) string {
	return FingerprintOfBytes(pub)
}

// FingerprintOfBytes returns the sha256 hex fingerprint of raw key bytes.
func FingerprintOfBytes(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}

// LocalFingerprints reads the key file (if any) and returns the local
// public-key fingerprints by algorithm ("ed25519", and "mldsa65" when
// the key file is hybrid).
func (c *Client) LocalFingerprints() (map[string]string, error) {
	path, err := c.SigningKeyPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := parseKeyFile(raw)
	if err != nil {
		return nil, fmt.Errorf("signing key file %s: %w", path, err)
	}
	edPriv := ed25519.NewKeyFromSeed(s.edSeed)
	fps := map[string]string{
		SigningAlg: FingerprintOf(edPriv.Public().(ed25519.PublicKey)),
	}
	if s.hybrid() {
		mlPub, _ := mldsa65PublicFromSeed(s.mldsaSeed)
		fps[SigningAlgMlDsa] = FingerprintOfBytes(mlPub)
	}
	return fps, nil
}

// LocalFingerprint reads the key file (if any) and returns its Ed25519
// fingerprint.
func (c *Client) LocalFingerprint() (string, error) {
	fps, err := c.LocalFingerprints()
	if err != nil {
		return "", err
	}
	return fps[SigningAlg], nil
}
