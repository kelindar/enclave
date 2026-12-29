package demo

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/kelindar/enclave/cloudflare"
	"github.com/kelindar/enclave/munito"
	"github.com/kelindar/enclave/sprites"
	"github.com/kelindar/enclave/upstash"
)

type Env map[string]string

func (env Env) Get(key string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return env[key]
}

func Cloudflare(env Env) (*cloudflare.Client, error) {
	token := env.Get("ENCLAVE_CLOUDFLARE_TOKEN")
	return cloudflare.New(cloudflare.Config{Endpoint: env.Get("ENCLAVE_CLOUDFLARE_URL"), Authenticate: func(req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}})
}

func Upstash(env Env) (*upstash.Client, error) {
	return upstash.New(upstash.Config{APIKey: env.Get("UPSTASH_BOX_API_KEY"), BaseURL: env.Get("UPSTASH_BOX_BASE_URL")})
}

func Munito(env Env) (*munito.Client, error) {
	return munito.New(munito.Config{APIKey: env.Get("MUNITO_API_KEY"), Endpoint: env.Get("MUNITO_ENDPOINT")})
}

func Sprites(env Env) (*sprites.Client, error) {
	return sprites.New(sprites.Config{Token: env.Get("SPRITES_TOKEN")})
}

// MustLoadEnv is the shared entry point for runnable examples.
func MustLoadEnv(required ...string) Env {
	env := ValueOrExit(LoadEnv())
	for _, key := range required {
		if env.Get(key) == "" {
			log.Fatalf("set %s", key)
		}
	}
	return env
}

// LoadEnv reads .env at the enclosing Go module root. The file is optional.
func LoadEnv() (Env, error) {
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	for {
		_, err := os.Stat(filepath.Join(dir, "go.mod"))
		if err == nil {
			return readEnv(filepath.Join(dir, ".env"))
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, nil
		}
		dir = parent
	}
}

func readEnv(path string) (Env, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	env := make(Env)
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, value, ok := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" || strings.ContainsAny(key, " \t\x00") {
			return nil, fmt.Errorf(".env line %d must use KEY=value", line)
		}
		env[key] = strings.TrimSpace(value)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read .env: %w", err)
	}
	return env, nil
}

// Name creates a fresh name for example providers that use caller-selected IDs.
func Name() string { return "enclave-example-" + strings.ToLower(rand.Text()) }

func ExitOnError(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func ValueOrExit[T any](value T, err error) T {
	ExitOnError(err)
	return value
}
