package sessions

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"time"

	"github.com/valkey-io/valkey-go"
)

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func trust(path string) (*tls.Config, error) {
	pem, err := os.ReadFile(path)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("missing TLS certificate")
	}
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, nil
}

type store struct {
	db  valkey.Client
	box cipher.AEAD
}

func newStore(mode string) (*store, error) {
	cfg, err := trust("/store.pem")
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(os.Getenv("SESSION_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid session key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := valkey.NewClient(valkey.ClientOption{
		InitAddress: []string{mode + "-store:6379"}, Username: "bff", Password: os.Getenv("SESSION_PASSWORD"),
		TLSConfig: cfg, ForceSingleClient: true, DisableCache: true, DisableRetry: true, Dialer: net.Dialer{Timeout: time.Second},
	})
	if err != nil {
		return nil, errors.New("session store unavailable")
	}
	return &store{db, box}, nil
}

func (s *store) seal(key string, value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(s.box.Seal(nil, nil, data, []byte(key))), nil // #nosec G407 -- NewGCMWithRandomNonce generates the nonce and requires a nil argument.
}
func (s *store) save(ctx context.Context, key string, value any, ttl time.Duration) error {
	raw, err := s.seal(key, value)
	if err != nil {
		return err
	}
	return s.db.Do(ctx, s.db.B().Set().Key(key).Value(raw).Nx().Px(ttl).Build()).Error()
}
func (s *store) load(ctx context.Context, key string, dest any, consume bool) (string, error) {
	cmd := s.db.B().Get().Key(key).Build()
	if consume {
		cmd = s.db.B().Getdel().Key(key).Build()
	}
	raw, err := s.db.Do(ctx, cmd).ToString()
	if err != nil {
		return "", err
	}
	data, err := s.box.Open(nil, nil, []byte(raw), []byte(key))
	if err != nil {
		return "", err
	}
	return raw, json.Unmarshal(data, dest)
}

// An expired, revoked or concurrently replaced record must never be recreated.
func (s *store) replace(ctx context.Context, key, original string, value any) (bool, error) {
	raw, err := s.seal(key, value)
	if err != nil {
		return false, err
	}
	const script = "if redis.call('GET',KEYS[1]) ~= ARGV[1] then return 0 end redis.call('SET',KEYS[1],ARGV[2],'XX','KEEPTTL') return 1"
	n, err := s.db.Do(ctx, s.db.B().Eval().Script(script).Numkeys(1).Key(key).Arg(original, raw).Build()).AsInt64()
	return n == 1, err
}
func (s *store) generation(ctx context.Context, subject string) (string, error) {
	value, err := s.db.Do(ctx, s.db.B().Get().Key("session:revoked:"+subject).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return "", nil
	}
	return value, err
}
