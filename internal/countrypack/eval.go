package countrypack

// DefaultGuardCostLimit is the default per-evaluation guard budget in abstract
// cost units when a caller does not supply one.
const DefaultGuardCostLimit uint64 = 10

// EvalOption configures one eligibility evaluation.
type EvalOption func(*evalConfig)

type evalConfig struct {
	evidenceChannel    string
	backdateAuthorized bool
	amendment          bool
	availableTypes     []string
	preview            bool
	guardCostLimit     uint64
}

// WithGuardCostLimit sets the per-evaluation guard cost limit in abstract cost
// units. Evaluation stops immediately when accumulated guard cost exceeds it.
func WithGuardCostLimit(limit uint64) EvalOption {
	return func(c *evalConfig) {
		c.guardCostLimit = limit
	}
}

func newEvalConfig(opts []EvalOption) evalConfig {
	cfg := evalConfig{evidenceChannel: "self_service", guardCostLimit: DefaultGuardCostLimit}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// WithEvidenceChannel selects the documentary rules for the request channel.
func WithEvidenceChannel(channel string) EvalOption {
	return func(c *evalConfig) { c.evidenceChannel = channel }
}
