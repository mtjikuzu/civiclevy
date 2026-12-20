package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// RelationshipsAsOf returns the dated head office, parent, subsidiary and VAT
// group links effective on day from the approved profile revision.
func (s *Service) RelationshipsAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day string) ([]party.Relationship, error) {
	if day == "" {
		day = s.clock.Now().UTC().Format("2006-01-02")
	}
	if !validDay(day) {
		return nil, validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}})
	}
	view, err := s.LookupByTIN(ctx, actor, requestID, tin)
	if err != nil {
		return nil, err
	}
	return activeRelationships(view.Profile.Relationships, day), nil
}

func activeRelationships(relationships []party.Relationship, day string) []party.Relationship {
	out := make([]party.Relationship, 0, len(relationships))
	for _, rel := range relationships {
		if rel.EffectiveStart != "" && rel.EffectiveStart <= day &&
			(rel.EffectiveEnd == "" || rel.EffectiveEnd > day) {
			out = append(out, rel)
		}
	}
	return out
}
