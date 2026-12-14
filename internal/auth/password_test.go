package auth

import (
	"strings"
	"testing"
)

func lowCost(t *testing.T) {
	t.Helper()
	old := HashParams
	HashParams = Params{MemoryKiB: 64, Time: 1, Threads: 1}
	t.Cleanup(func() { HashParams = old })
}

func TestDefaultParamsMatchThePlan(t *testing.T) {
	if HashParams != (Params{MemoryKiB: 64 * 1024, Time: 3, Threads: 2}) {
		t.Fatalf("default Argon2id parameters changed: %+v", HashParams)
	}
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("not the expected PHC prefix: %s", h)
	}
	_, salt, key, err := parsePHC(h)
	if err != nil || len(salt) != 16 || len(key) != 32 {
		t.Errorf("salt %d bytes, key %d bytes, err %v", len(salt), len(key), err)
	}
	if ok, rehash := VerifyPassword("correct horse battery staple", h); !ok || rehash {
		t.Errorf("verify = %v, rehash = %v", ok, rehash)
	}
}

func TestVerifyAndRehash(t *testing.T) {
	lowCost(t)
	h, _ := HashPassword("correct horse battery staple")
	h2, _ := HashPassword("correct horse battery staple")
	if h == h2 {
		t.Error("two hashes of the same password are identical (salt not random)")
	}
	if ok, _ := VerifyPassword("correct horse battery stapl", h); ok {
		t.Error("wrong password verified")
	}
	if ok, _ := VerifyPassword("", h); ok {
		t.Error("empty password verified")
	}
	if ok, _ := VerifyPassword(strings.Repeat("a", maxPasswordLen+1), h); ok {
		t.Error("oversized password verified")
	}

	// Parameters change: old hashes still verify and ask for an upgrade.
	HashParams = Params{MemoryKiB: 128, Time: 2, Threads: 1}
	if ok, rehash := VerifyPassword("correct horse battery staple", h); !ok || !rehash {
		t.Errorf("old hash: ok=%v rehash=%v, want true/true", ok, rehash)
	}
	h3, _ := HashPassword("correct horse battery staple")
	if ok, rehash := VerifyPassword("correct horse battery staple", h3); !ok || rehash {
		t.Errorf("new hash: ok=%v rehash=%v, want true/false", ok, rehash)
	}

	for _, bad := range []string{"", "plain", "$argon2i$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=18$m=64,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", "$argon2id$v=19$m=99999999999,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=64,t=1,p=1$!!$aGFzaGhhc2hoYXNoaGFzaA", "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$"} {
		if ok, _ := VerifyPassword("x", bad); ok {
			t.Errorf("malformed hash %q verified", bad)
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	if n := len(commonPasswords()); n < 9000 {
		t.Fatalf("common password list has only %d entries", n)
	}
	good := []string{"correct horse battery staple", "Tr0ub4dor&3-xkcd", "пароль-длинный-очень", "k7qd-m2xp-9fhw-3tbn"}
	for _, p := range good {
		if err := CheckPasswordPolicy(p, "alice"); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
	bad := []string{"", "short", "seven77", "unbelievable", "UNBELIEVABLE", "password1234", "1234password!!", "qwerty123456",
		"aaaaaaaaaaaaaaaa", "my-alice-password", "ALICE-2026-xyzzy", strings.Repeat("ab", 600), "bad\xffbytes-here-12"}
	for _, p := range bad {
		if err := CheckPasswordPolicy(p, "alice"); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if err := CheckPasswordPolicy("global-warming-xyzzy", "al"); err != nil {
		t.Errorf("short username blocks ordinary passwords: %v", err)
	}
	// Length is counted in characters, not bytes.
	if err := CheckPasswordPolicy("ééé-ààà", "alice"); err == nil {
		t.Error("7 characters (13 bytes) accepted")
	}
}

func TestTemporaryPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p := TemporaryPassword()
		if len(p) != 19 || seen[p] {
			t.Fatalf("bad or repeated temporary password %q", p)
		}
		seen[p] = true
		if err := CheckPasswordPolicy(p, "alice"); err != nil {
			t.Fatalf("temporary password %q fails the policy: %v", p, err)
		}
		if strings.ContainsAny(p, "01loi") {
			t.Fatalf("temporary password %q contains look-alike characters", p)
		}
	}
}
