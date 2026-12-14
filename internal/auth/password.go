package auth

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Params are the Argon2id cost parameters.
type Params struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
}

// HashParams are the parameters used for new hashes: m=64 MiB, t=3, p=2.
// Existing hashes with other parameters are upgraded at the next login.
// It is a variable only so tests can lower the cost.
var HashParams = Params{MemoryKiB: 64 * 1024, Time: 3, Threads: 2}

const (
	saltLen = 16
	keyLen  = 32

	// MinPasswordLen is the minimum password length, in characters.
	MinPasswordLen = 8
	// maxPasswordLen bounds the work an unauthenticated request can cause.
	maxPasswordLen = 1024
)

// hashSlots caps concurrent Argon2 computations: each needs 64 MiB, and the
// process is meant to stay well under 512 MiB on a Raspberry Pi.
var hashSlots = make(chan struct{}, 3)

// HashPassword returns the PHC-format Argon2id hash of password.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	p := HashParams
	key := derive(password, salt, p, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.MemoryKiB, p.Time, p.Threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword checks password against a PHC hash. needsRehash is true
// when the hash is valid but was made with parameters other than HashParams.
func VerifyPassword(password, encoded string) (ok, needsRehash bool) {
	p, salt, want, err := parsePHC(encoded)
	if err != nil || len(password) > maxPasswordLen {
		return false, false
	}
	got := derive(password, salt, p, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return false, false
	}
	return true, p != HashParams || len(salt) != saltLen || len(want) != keyLen
}

func derive(password string, salt []byte, p Params, n uint32) []byte {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, n)
}

func parsePHC(encoded string) (p Params, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return p, nil, nil, errors.New("auth: not an argon2id hash")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return p, nil, nil, errors.New("auth: unsupported argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Time, &p.Threads); err != nil {
		return p, nil, nil, errors.New("auth: bad argon2 parameters")
	}
	// Refuse absurd costs from a corrupted row rather than allocating them.
	if p.MemoryKiB < 8 || p.MemoryKiB > 1<<20 || p.Time < 1 || p.Time > 64 || p.Threads < 1 {
		return p, nil, nil, errors.New("auth: argon2 parameters out of range")
	}
	if salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(salt) < 8 {
		return p, nil, nil, errors.New("auth: bad salt")
	}
	if key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(key) < 16 {
		return p, nil, nil, errors.New("auth: bad hash")
	}
	return p, salt, key, nil
}

// dummyHash is verified when a login names an unknown user, so that the
// response takes as long as for a real one and reveals nothing.
var dummyHash = sync.OnceValue(func() string {
	h, _ := HashPassword("unknown-user-placeholder")
	return h
})

//go:embed common_passwords.txt
var commonPasswordsFile []byte

// commonPasswords is the ~10k most common passwords (SecLists, MIT license),
// lower-cased.
var commonPasswords = sync.OnceValue(func() map[string]struct{} {
	m := make(map[string]struct{}, 10000)
	sc := bufio.NewScanner(bytes.NewReader(commonPasswordsFile))
	for sc.Scan() {
		if w := strings.ToLower(strings.TrimSpace(sc.Text())); w != "" {
			m[w] = struct{}{}
		}
	}
	return m
})

// PolicyError explains, in words fit for the UI, why a password was refused.
type PolicyError struct{ Message string }

func (e *PolicyError) Error() string { return e.Message }

// CheckPasswordPolicy enforces the password rules: at least MinPasswordLen characters,
// not a well-known password, not trivially derived from the username.
func CheckPasswordPolicy(password, username string) error {
	if !utf8.ValidString(password) {
		return &PolicyError{"The password contains invalid characters."}
	}
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return &PolicyError{fmt.Sprintf("The password must be at least %d characters long.", MinPasswordLen)}
	}
	if len(password) > maxPasswordLen {
		return &PolicyError{"The password is too long."}
	}
	lower := strings.ToLower(password)
	// Many entries of the common list are shorter than the minimum,
	// so also refuse a common password padded with digits or punctuation
	// ("password1234", "!!qwerty2024"): that is the first thing people try.
	core := strings.TrimFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) })
	_, common := commonPasswords()[lower]
	_, commonCore := commonPasswords()[core]
	if common || (commonCore && len(core) >= 4) {
		return &PolicyError{"This password is too common. Choose a less predictable one."}
	}
	if strings.Count(password, password[:1]) == len(password) {
		return &PolicyError{"The password cannot be a single repeated character."}
	}
	// Only for names long enough to be meaningful: a user called "al" must
	// still be able to pick a password containing "al".
	if len(username) >= 4 && strings.Contains(lower, strings.ToLower(username)) {
		return &PolicyError{"The password must not contain your username."}
	}
	return nil
}

// tempAlphabet avoids look-alike characters (0/o, 1/l/i) because temporary
// passwords are read aloud or copied by hand.
const tempAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// TemporaryPassword returns a random one-time password such as
// "k7qd-m2xp-9fhw-3tbn" (about 79 bits).
func TemporaryPassword() string {
	var b strings.Builder
	buf := make([]byte, 1)
	for i := 0; i < 16; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		for {
			rand.Read(buf)
			// Rejection sampling keeps the distribution uniform.
			if int(buf[0]) < 256-256%len(tempAlphabet) {
				b.WriteByte(tempAlphabet[int(buf[0])%len(tempAlphabet)])
				break
			}
		}
	}
	return b.String()
}
