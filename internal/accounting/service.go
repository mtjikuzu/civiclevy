package accounting

import "fmt"

// Service is the Accounting application service.
type Service struct {
	movements     map[string]movementKind
	silentCharges bool
}

// NewService validates the supplied handlers against the pack's posting
// rules before accepting instructions. Only kinds with a handler are active.
func NewService(hasPostingRule func(kind string) bool, handlers ...MovementHandler) (*Service, error) {
	movements := movementKinds()
	for _, handler := range handlers {
		kind := handler.Kind
		movement, ok := movements[kind]
		switch {
		case !ok:
			return nil, fmt.Errorf("movement %q: %w", kind, ErrKindUnknown)
		case movement.handle != nil:
			return nil, fmt.Errorf("movement %q: duplicate handler", kind)
		case handler.Handle == nil:
			return nil, fmt.Errorf("movement %q: nil handler", kind)
		case !dynamicPostingKind(kind) && (hasPostingRule == nil || !hasPostingRule(kind)):
			return nil, fmt.Errorf("movement %q: missing posting rule", kind)
		}
		movement.handle = handler.Handle
		movements[kind] = movement
	}
	return &Service{movements: movements}, nil
}

func dynamicPostingKind(kind string) bool {
	return kind == NonTaxReceiptKind || kind == RefundAgencyOffsetKind
}
