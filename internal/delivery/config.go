package delivery

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

// Config controls retry, lease and polling behaviour for event delivery.
type Config struct {
	MaxAttempts   int
	RetryBase     time.Duration
	RetryMax      time.Duration
	LeaseDuration time.Duration
	PollInterval  time.Duration
}

// DefaultConfig returns the built-in delivery policy: three attempts with
// exponential backoff starting at one minute, capped at fifteen minutes.
func DefaultConfig() Config {
	return Config{
		MaxAttempts:   3,
		RetryBase:     time.Minute,
		RetryMax:      15 * time.Minute,
		LeaseDuration: 30 * time.Second,
		PollInterval:  time.Second,
	}
}

func (c Config) normalized() Config {
	def := DefaultConfig()
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = def.MaxAttempts
	}
	if c.RetryBase <= 0 {
		c.RetryBase = def.RetryBase
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = def.LeaseDuration
	}
	if c.PollInterval <= 0 {
		c.PollInterval = def.PollInterval
	}
	return c
}

// RetryDelay returns the backoff-derived deadline after failedAttempt failures.
// The delay starts at RetryBase and doubles for each further failure, capped by
// RetryMax when one is configured.
func (c Config) RetryDelay(failedAttempt int) time.Duration {
	base := c.RetryBase
	if base <= 0 {
		base = DefaultConfig().RetryBase
	}
	if failedAttempt < 1 {
		failedAttempt = 1
	}
	delay := base
	for i := 1; i < failedAttempt; i++ {
		if c.RetryMax > 0 && delay >= c.RetryMax {
			return c.RetryMax
		}
		if delay > math.MaxInt64/2 {
			if c.RetryMax > 0 {
				return c.RetryMax
			}
			return delay
		}
		delay *= 2
	}
	if c.RetryMax > 0 && delay > c.RetryMax {
		return c.RetryMax
	}
	return delay
}

// ConfigFromEnv parses delivery configuration from environment values. Empty
// values keep the defaults; invalid values return an error so startup fails.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := DefaultConfig()
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	var err error
	if cfg.MaxAttempts, err = positiveIntEnv(getenv, "CIVICLEVY_DELIVERY_MAX_ATTEMPTS", cfg.MaxAttempts); err != nil {
		return Config{}, err
	}
	if cfg.RetryBase, err = positiveDurationEnv(getenv, "CIVICLEVY_DELIVERY_RETRY_BASE", cfg.RetryBase); err != nil {
		return Config{}, err
	}
	if cfg.RetryMax, err = nonNegativeDurationEnv(getenv, "CIVICLEVY_DELIVERY_RETRY_MAX", cfg.RetryMax); err != nil {
		return Config{}, err
	}
	if cfg.LeaseDuration, err = positiveDurationEnv(getenv, "CIVICLEVY_DELIVERY_LEASE_DURATION", cfg.LeaseDuration); err != nil {
		return Config{}, err
	}
	if cfg.PollInterval, err = positiveDurationEnv(getenv, "CIVICLEVY_DELIVERY_POLL_INTERVAL", cfg.PollInterval); err != nil {
		return Config{}, err
	}
	if cfg.RetryMax > 0 && cfg.RetryMax < cfg.RetryBase {
		return Config{}, fmt.Errorf("CIVICLEVY_DELIVERY_RETRY_MAX must not be below CIVICLEVY_DELIVERY_RETRY_BASE")
	}
	return cfg, nil
}

func positiveIntEnv(getenv func(string) string, key string, fallback int) (int, error) {
	raw := getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return value, nil
}

func positiveDurationEnv(getenv func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", key)
	}
	return value, nil
}

func nonNegativeDurationEnv(getenv func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("%s must be a non-negative duration", key)
	}
	return value, nil
}
