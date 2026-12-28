package countrypack

import (
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

const accountingWriteOffs = "accounting.writeOffs"

// WriteOffPolicy declares the four statutory write-off tiers.
type WriteOffPolicy struct {
	// AccrueDuringWriteOff includes the written-off interval when charges
	// are recomputed after reinstatement. The default leaves that gap intact.
	AccrueDuringWriteOff bool                    `json:"accrueDuringWriteOff"`
	Tiers                map[string]WriteOffTier `json:"tiers"`
}

// WriteOffTier states whether a write-off extinguishes the legal debt, the
// time bar in years and the approval chain that must approve it.
type WriteOffTier struct {
	Extinguishes    bool             `json:"extinguishes"`
	StatuteBarYears int              `json:"statuteBarYears"`
	Chain           []approval.Level `json:"chain"`
}

// LimitationYears returns the longest time bar declared by the write-off
// tiers, the point past which debt is statute barred under every tier.
func (w WriteOffPolicy) LimitationYears() int {
	longest := 0
	for _, tier := range w.Tiers {
		if tier.StatuteBarYears > longest {
			longest = tier.StatuteBarYears
		}
	}
	return longest
}

var writeOffTiers = []string{"W1", "W2", "W3", "W4"}

func (p *Pack) checkWriteOffs() error {
	if len(p.Accounting.WriteOffs.Tiers) != len(writeOffTiers) {
		return invalid(accountingWriteOffs, reasonMissingCode)
	}
	for _, tier := range writeOffTiers {
		policy, ok := p.Accounting.WriteOffs.Tiers[tier]
		if !ok {
			return invalid(accountingWriteOffs, reasonMissingCode)
		}
		setting := accountingWriteOffs + "." + tier
		if policy.StatuteBarYears < 0 || policy.StatuteBarYears > 999 {
			return invalid(setting+".statuteBarYears", reasonImpossibleRange)
		}
		if _, err := p.WriteOffApproval(tier); err != nil {
			return err
		}
		if p.Accounting.Vouchers.Types["write_off_"+strings.ToLower(tier)] == "" {
			return invalid(setting, reasonMissingCode)
		}
	}
	return nil
}

// WriteOffApproval validates one tier's approval chain against the accounting
// approval roles and returns it in the shape the shared evaluator pins.
func (p *Pack) WriteOffApproval(tier string) (approval.Review, error) {
	policy, ok := p.Accounting.WriteOffs.Tiers[tier]
	if !ok {
		return approval.Review{}, invalid(accountingWriteOffs, reasonMissingCode)
	}
	setting := accountingWriteOffs + "." + tier
	r := approval.Review{
		Roles:    p.approvalRoles(),
		Schedule: approval.Schedule{Chain: slices.Clone(policy.Chain)},
	}
	if err := r.Schedule.Validate(p.ApprovalRoles()); err != nil {
		return approval.Review{}, invalid(setting, err.Error())
	}
	if err := r.Schedule.Validate(p.Permissions["approve_accounting_request"]); err != nil {
		return approval.Review{}, invalid(setting, err.Error())
	}
	return r, nil
}
