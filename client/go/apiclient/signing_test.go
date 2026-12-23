package apiclient

import (
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// Python<->Go ML-DSA-65 interop vector. Fixed seed 00..1f, fixed
// canonical v2 string for GET /quota at ts 1700000000, nonce interop-1,
// empty body. interopPythonSigB64 was produced by pyca/cryptography
// (MLDSA65PrivateKey.from_seed_bytes) over that string; the matching
// Go-produced signature is verified in tests/test_signing.py. Both
// implementations derive interopPubkeyB64 from the seed.
const interopPythonSigB64 = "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" +
	"AAAAAAAAAAAABwsVGSMm"

const interopPubkeyB64 = "SGg9kZeOMes93biwRzSC0riKX2JZSf2PWKVh5pa9TCfQWzjbsu3wHmZO/YG+HqiTaIzmiqLV" +
	"HFlY+LvG606J7mfSwDIJVNVyEsrHIp/x1urwOSi9UVEfjYjYR3NsfeJzDVl45UEHExYJeIZ3" +
	"Eb9VOaC/xMNQwr5XK68O4uL7Fsz+oIAo2ZrEmuu3WTfdzhEc2rYv/zzqi6IjPR5W+8XFoecm" +
	"3mP63SrwFrEZF3+j2XGi2Sdxc/zlW2d0WvC3wh1Zfb65Pmoy80HEmlqL6eglCI0fKqRRVdbI" +
	"rhU2fk6wA7j994UQcZSXOfn/8JAj6vRRBNKoSkWQbu1GcaRNwo0nmHu1XfaenoVh9hqApyaZ" +
	"UDhl/tm37nKo4XoZxAgUT0spr+9wMcOm2FcWELQsn0ISRaiPGX4WgSsDEVm2W5aH5bPpNMUi" +
	"WumKebpz0rOZ1zUQ7/rRnlO4RQ8LqPzhAS/ZjSYKdKqqE/riSaAGscNPW6C4gvJjeCIvs28i" +
	"g8JD8P/rXxu0FKCnDVXj1ApWtsvIiuHwO3sogtmN7qKOFFyd7f2OrxzvLtlKiwUPiWT0bR6g" +
	"0MKkPg3aYYKtv09u0XW2dCJXhZvyLzpBfs8fnYkxe15TnVh68WueExPgRRT/pkuos/8rgyH4" +
	"gRyz+wIsj2ROcKS4Ci+/7mBKu3N5CR6o5sXHTfwCg2ZrQMB5OHACggShNr9dqVaOt5jTSQOL" +
	"2wwR4DRF54R8tQacdc8orGAcd5nZWCEN28siblGv758d5HsHOHPW0/l0Vr7eCFCC50opiyzU" +
	"j0swkxVfNmyPpgHGr4WN+jLAhJGyopiH+QM1lJpdbtqmeYgqOpXWv22XCiIfS509jL84Svga" +
	"rJXisylOBHiayDcnpdwEVZ+Wr0HYoFNRb+7uvFJ0brarKBngkQhxDYNfAR+mMGWHKtM01c3/" +
	"srIxBQfpL8mTrjF9qX9PMJza8PZ+2Z2QIVV2CDhJ+VOyRtf+2z/bZ2eYUKWtQE5kFH+3z09q" +
	"7d0Fr7S4NJaNH+iAFJYNzl2UIjZSbhKkeNaeX75pcDELMIwGhFAYz8eyq0MKE6axrHuwLMy7" +
	"PZEawvEQaGE/vgKb/c4Cz1zTiVDtcsg5RO37x1YVr4f4ZMBR88VUVsVBKGOkDAbR2rVivf8F" +
	"cbjTw5F7vTAIgLul6Zgjm5X6kbfWQW1POYs6280wmD7TWStNnvfUI2/QD1DZiqU6I1rEFycg" +
	"932WFyZymAz+j/elpwJ4PtwroxsiWQFaES/H9GipwvlGQDkALTDvZ4tMt5i8EWIWv3qafBi6" +
	"A7e1j9B1FdMRUEnTYUvnoH50QwB1DfHSxYdTOJBZ6vw9eFzN0xwHZIvtwDpcO4rUbQZNWcE9" +
	"VzdHKfxOKVNi4qUZEgRTBCi8FSKvoo/1/hZV4wTKW8jCetDgxqOd1N8olWwUs4zJNoLO/kAr" +
	"vV6C0pxGTkTrXTe0j8Vo3+DMbo4WuuoF5RNVkPGSlOc+g2ewIW27gVAwud5VkT8IA5xCNRxZ" +
	"5VFd1a+OCJoV5iXo9t7mOThsRkl9eiYyiHdN5YGn3pYptBtEJBQfl4+4MxII797DxuDeObxX" +
	"Bj89zWxHA3PAiJHqKcvHzG1kg7iIkIOs6GqntRscLP5uKtGNl842+8VupC+ul+anrBFIZEeM" +
	"Nm3x67HnsRqQmFBP1Zdb3x9J3HAAK2PBc5qdJj+61Ac/ap9sK4r0tMMyoQOgz/pd7rLQYso8" +
	"IV/TYAJr58UWT0pEJO90lIgE1m9GSHcyyCAseVR4ZHtOpx1ifAhgJMyjVKQfCHezjxmzd0rS" +
	"CVyNpTsGniHHauLSAH4WcZ7UAIDTNPfaUun1pZkEOcrwg6lbgz8CrRCgjBptDyYMAHKFvUov" +
	"R3A6Wu9GUofSU7GKwiUUMWIQ/1ZoFLEPh6KT1vGZ08OVmZDQwSaLT1DV+fzvu/I3vQwouAGC" +
	"1mWXQfFPEL+7IbuhKrYgqiOW9WwGhrTqkBeZAiQhay/orXbEqRSO75qGo2Naaqd7wdz7b7pZ" +
	"p339qbdTDcDKhkjI2XNzjgG6uPCLSQXoSqRkG9YCQQzZdSAmXy8jHys14V6y+gTSvZTVp3q6" +
	"8eDhYQEKmQCH9bRuqYiyvAUS/aD6kj2t1sRcUwHQlINnMmW1qy4Q9LpSD2u61WSlw9Xie9sI" +
	"D30g4TKWoxgZVMOcZJyUPr4X31wfeq4Kj+EmxHdYWl1NZIoNAItq9ejNMb5pqSltTz/SXthv" +
	"Ih5Lk/ZfWSmWdTNiS5I1dQwwcHVQtYU20QmnExxaW75KVxVWfBJTSux2YHYe67n64okcd0WJ" +
	"uA5WatVX3e9zZxlrcifqmHDvCd3+x51rkxmmh5tSBddr96ulrPM6+1nRf8VOaDg9a+Wgjptm" +
	"2lPc3gCLspS4WCvRMs3MSZWf28IeUnIYgMitA1LHnwOkO72ExM39xsUpAF4efNmjSacWijVW" +
	"m6XeqBiWjVqRRmvW5k4gv2JBcZivxOgcKN137UAoIyOYtS+96GvIT0dbkBZxDOKqvBGga026" +
	"yQHsFs82XKPy1TgTlIppOg+T55xGyl1abco9KMpQrRi9E/ylUFndmxhfefnEcZak6BshBLxG" +
	"CgUeAvLoRE8="

func TestMlDsaInteropVector(t *testing.T) {
	seed := make([]byte, mldsa65.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	pub, priv := mldsa65PublicFromSeed(seed)
	if got := base64.StdEncoding.EncodeToString(pub); got != interopPubkeyB64 {
		t.Fatalf("derived pubkey mismatch:\n got %s\nwant %s", got, interopPubkeyB64)
	}
	canonical := canonicalV2(SigningAlgMlDsa, "GET", "/quota",
		"1700000000", "interop-1", nil)
	want := "crossroads-sign-v2\nmldsa65\nGET\n/quota\n1700000000\n" +
		"interop-1\n" +
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if canonical != want {
		t.Fatalf("canonical v2 mismatch:\n got %q\nwant %q", canonical, want)
	}
	var pk mldsa65.PublicKey
	if err := pk.UnmarshalBinary(pub); err != nil {
		t.Fatal(err)
	}
	pySig, err := base64.StdEncoding.DecodeString(interopPythonSigB64)
	if err != nil {
		t.Fatal(err)
	}
	if !mldsa65.Verify(&pk, []byte(canonical), nil, pySig) {
		t.Fatal("Go failed to verify Python ML-DSA signature")
	}
	// And a fresh Go signature verifies under the same key.
	sig := make([]byte, mldsa65.SignatureSize)
	if err := mldsa65.SignTo(priv, []byte(canonical), nil, true, sig); err != nil {
		t.Fatal(err)
	}
	if !mldsa65.Verify(&pk, []byte(canonical), nil, sig) {
		t.Fatal("Go failed to verify its own ML-DSA signature")
	}
	if mldsa65.Verify(&pk, []byte(canonical+"x"), nil, sig) {
		t.Fatal("tampered canonical string verified")
	}
}

func TestParseKeyFile(t *testing.T) {
	legacy := make([]byte, ed25519.SeedSize)
	s, err := parseKeyFile(legacy)
	if err != nil || s.hybrid() {
		t.Fatalf("legacy key file: signer=%v err=%v", s, err)
	}
	hybrid := make([]byte, ed25519.SeedSize+mldsa65.SeedSize)
	s, err = parseKeyFile(hybrid)
	if err != nil || !s.hybrid() {
		t.Fatalf("hybrid key file: signer=%v err=%v", s, err)
	}
	if _, err := parseKeyFile(make([]byte, 10)); err == nil {
		t.Fatal("bad key file length accepted")
	}
}

func TestSignRequestHybridHeaders(t *testing.T) {
	s := &signer{
		edSeed:    make([]byte, ed25519.SeedSize),
		mldsaSeed: make([]byte, mldsa65.SeedSize),
	}
	req, err := http.NewRequest("GET", "https://example.invalid/quota", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.signRequest(req, nil, "ag_test"); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("X-Signature") == "" ||
		req.Header.Get("X-Signature-MlDsa") == "" {
		t.Fatal("hybrid headers missing")
	}
	mlSig, err := base64.StdEncoding.DecodeString(
		req.Header.Get("X-Signature-MlDsa"))
	if err != nil || len(mlSig) != mldsa65.SignatureSize {
		t.Fatalf("ML-DSA signature header: len=%d err=%v", len(mlSig), err)
	}
	// Legacy signer: v1, no ML-DSA header.
	legacy := &signer{edSeed: make([]byte, ed25519.SeedSize)}
	req2, _ := http.NewRequest("GET", "https://example.invalid/quota", nil)
	if err := legacy.signRequest(req2, nil, "ag_test"); err != nil {
		t.Fatal(err)
	}
	if req2.Header.Get("X-Signature") == "" ||
		req2.Header.Get("X-Signature-MlDsa") != "" {
		t.Fatal("legacy headers wrong")
	}
	if !strings.HasPrefix(canonicalV2(SigningAlg, "GET", "/quota", "1",
		"n", nil), "crossroads-sign-v2\ned25519\nGET\n") {
		t.Fatal("canonical v2 ed25519 prefix wrong")
	}
}
