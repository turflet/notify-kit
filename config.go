package notifykit

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vishalyadav0987/notifykit/internal/app"
)

// Role selects which processes run.
type Role string

const (
	RoleAPI    Role = "api"    // HTTP API only
	RoleWorker Role = "worker" // outbox worker, retry scheduler, delivery workers
	RoleAll    Role = "all"    // both (local development)
)

// Config is the central service configuration (environment-driven).
type Config struct {
	Role     Role
	HTTPAddr string

	// DatabaseURL is NotifyKit's OWN central PostgreSQL.
	DatabaseURL string
	DBMaxConns  int

	RedisAddr     string
	RedisUsername string
	RedisPassword string
	RedisDB       int
	RedisTLS      bool

	// APIKeyPepper keys the HMAC of stored API keys (>= 32 bytes, secret).
	APIKeyPepper string
	// EncryptionKeys: "1:<base64 32B>,2:<base64 32B>"; EncryptionActiveKey
	// selects the version used for new ciphertexts.
	EncryptionKeys      string
	EncryptionActiveKey int
	// PlatformToken enables /api/v1/platform (>= 32 chars). Empty disables it.
	PlatformToken string

	RateLimitRPS   float64
	RateLimitBurst int

	QueuePrefix string

	Delivery app.DeliveryPolicy
	Workers  WorkerConfig
}

// WorkerConfig tunes background processes.
type WorkerConfig struct {
	Concurrency        int
	OutboxBatchSize    int
	OutboxPollInterval time.Duration
	RetryBatchSize     int
	RetryPollInterval  time.Duration
	AsynqMaxRetry      int
	TaskTimeout        time.Duration
	DeliveryLease      time.Duration
	OutboxLease        time.Duration
}

// LoadConfig reads the environment. See docs/deployment.md for the list.
func LoadConfig() (Config, error) {
	c := Config{
		Role:                Role(env("NOTIFYKIT_ROLE", "all")),
		HTTPAddr:            env("NOTIFYKIT_HTTP_ADDR", ":8080"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		DBMaxConns:          envInt("NOTIFYKIT_DB_MAX_CONNS", 25),
		RedisAddr:           env("REDIS_ADDR", "localhost:6379"),
		RedisUsername:       os.Getenv("REDIS_USERNAME"),
		RedisPassword:       os.Getenv("REDIS_PASSWORD"),
		RedisDB:             envInt("REDIS_DB", 0),
		RedisTLS:            envBool("REDIS_TLS"),
		APIKeyPepper:        os.Getenv("NOTIFYKIT_API_KEY_PEPPER"),
		EncryptionKeys:      os.Getenv("NOTIFYKIT_ENCRYPTION_KEYS"),
		EncryptionActiveKey: envInt("NOTIFYKIT_ENCRYPTION_ACTIVE_KEY", 1),
		PlatformToken:       os.Getenv("NOTIFYKIT_PLATFORM_TOKEN"),
		RateLimitBurst:      envInt("NOTIFYKIT_RATE_LIMIT_BURST", 100),
		QueuePrefix:         env("NOTIFYKIT_QUEUE_PREFIX", "notifykit"),
		Workers: WorkerConfig{
			Concurrency:   envInt("NOTIFYKIT_WORKER_CONCURRENCY", 10),
			AsynqMaxRetry: envInt("NOTIFYKIT_ASYNQ_MAX_RETRY", 3),
		},
	}
	if v := os.Getenv("NOTIFYKIT_RATE_LIMIT_RPS"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			return c, errors.New("NOTIFYKIT_RATE_LIMIT_RPS must be a positive number")
		}
		c.RateLimitRPS = f
	}
	if c.DatabaseURL == "" && os.Getenv("DB_HOST") != "" {
		c.DatabaseURL = (&url.URL{
			Scheme: "postgres", User: url.UserPassword(os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD")),
			Host: env("DB_HOST", "localhost") + ":" + env("DB_PORT", "5432"), Path: os.Getenv("DB_NAME"),
			RawQuery: "sslmode=" + env("DB_SSLMODE", "require"),
		}).String()
	}
	return c, c.applyDefaults()
}

func (c *Config) applyDefaults() error {
	c.Delivery = c.Delivery.WithDefaults()
	w := &c.Workers
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	defD := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&w.Concurrency, 10)
	def(&w.OutboxBatchSize, 50)
	def(&w.RetryBatchSize, 100)
	def(&w.AsynqMaxRetry, 3)
	defD(&w.OutboxPollInterval, 2*time.Second)
	defD(&w.RetryPollInterval, 5*time.Second)
	defD(&w.DeliveryLease, 5*time.Minute)
	defD(&w.OutboxLease, 5*time.Minute)
	defD(&w.TaskTimeout, max(c.Delivery.EmailTimeout, c.Delivery.PushTimeout)+15*time.Second)
	if c.QueuePrefix == "" {
		c.QueuePrefix = "notifykit"
	}
	if c.HTTPAddr == "" {
		c.HTTPAddr = ":8080"
	}
	return nil
}

// Validate reports every configuration problem at once.
func (c *Config) Validate() error {
	var errs []error
	switch c.Role {
	case RoleAPI, RoleWorker, RoleAll:
	default:
		errs = append(errs, fmt.Errorf("NOTIFYKIT_ROLE must be api, worker or all (got %q)", c.Role))
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL (or DB_HOST/DB_USER/...) is required"))
	}
	if len(c.APIKeyPepper) < 32 {
		errs = append(errs, errors.New("NOTIFYKIT_API_KEY_PEPPER must be at least 32 bytes"))
	}
	if c.PlatformToken != "" && len(c.PlatformToken) < 32 {
		errs = append(errs, errors.New("NOTIFYKIT_PLATFORM_TOKEN must be at least 32 characters"))
	}
	if c.Delivery.HeartbeatInterval >= c.Workers.DeliveryLease {
		errs = append(errs, errors.New("heartbeat interval must be shorter than the delivery lease"))
	}
	if c.Workers.OutboxLease <= time.Minute {
		errs = append(errs, errors.New("outbox lease must exceed the 1m outbox heartbeat"))
	}
	return errors.Join(errs...)
}

func (c *Config) redisTLS() *tls.Config {
	if !c.RedisTLS {
		return nil
	}
	host, _, _ := strings.Cut(c.RedisAddr, ":")
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

func env(k, d string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return d
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func envBool(k string) bool {
	b, _ := strconv.ParseBool(os.Getenv(k))
	return b
}
