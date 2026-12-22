package countrypack

// DefaultGuardCostLimit is the default per-evaluation guard budget in abstract
// cost units when a caller does not supply one.
const DefaultGuardCostLimit uint64 = 10

// EvalOption configures one eligibility evaluation.
type EvalOption func(*evalConfig)

type evalConfig struct {
	records            *VATRecords
	evaluationDay      string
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

// WithEvaluationDay separates the eligibility decision from the effective
// day used to check membership and branch status for a backdated activation.
func WithEvaluationDay(day string) EvalOption {
	return func(c *evalConfig) { c.evaluationDay = day }
}
