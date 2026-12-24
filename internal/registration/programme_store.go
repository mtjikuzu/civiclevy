package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Lock the taxpayer's party before checking conflicts. Two applications for
// the same taxpayer cannot both pass a fresh check against the same snapshot.
func lockProgramme(ctx context.Context, tx pgx.Tx, ref string) (programmeApplication, error) {
	a := programmeApplication{Reference: ref}
	err := tx.QueryRow(ctx, `SELECT t.reference,p.reference,p.office,`+store.AssignmentSegmentSQL+`,
 COALESCE(a.revision,0),COALESCE(a.state,''),COALESCE(a.programme,''),a.checklist,a.digests,
 COALESCE(a.reviewer,''),COALESCE(a.pack_version,''),d.revision
 FROM party_application d
 LEFT JOIN programme_application a ON a.reference=d.reference
 JOIN party p ON p.owner=d.owner AND p.kind=d.kind
 JOIN taxpayer t ON t.party=p.reference AND (a.taxpayer IS NULL OR t.reference=a.taxpayer)
 WHERE d.reference=$1 AND d.owner<>''
 ORDER BY p.created_at DESC,p.reference DESC LIMIT 1 FOR UPDATE OF p`, ref).Scan(
		&a.taxpayer, &a.party, &a.office, &a.segment, &a.Revision, &a.State, &a.Programme, &a.Checklist, &a.Digests, &a.reviewer, &a.edition, &a.evidenceRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, domain.ErrNotFound
	}
	return a, err
}

func checkProgrammeConflict(ctx context.Context, tx pgx.Tx, party, code, exclude, day string, conflicts []string) error {
	subtypes := []string{programmePrefix + code}
	for _, other := range conflicts {
		subtypes = append(subtypes, programmePrefix+other)
	}
	var conflict bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accreditation_exemption
 WHERE party=$1 AND subtype=ANY($2) AND reference<>$3 AND state='active'
 AND valid_start<=$4::date AND valid_end>$4::date)`, party, subtypes, exclude, day).Scan(&conflict)
	if conflict {
		return domain.NewConflict(domain.ReasonProgrammeConflict, "/programme", "conflicting programme is already active")
	}
	return err
}

func saveProgramme(ctx context.Context, tx pgx.Tx, a programmeApplication, d Application, now time.Time) error {
	tag, err := tx.Exec(ctx, `INSERT INTO programme_application
 (reference,evidence_revision,taxpayer,programme,checklist,digests,pack_version,revision,state,submitter,reviewer,reason,approver,accreditation)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,''),$12,NULLIF($13,''),NULLIF($14,''))
 ON CONFLICT(reference) DO UPDATE SET
 evidence_revision=excluded.evidence_revision,programme=excluded.programme,checklist=excluded.checklist,
 digests=excluded.digests,pack_version=excluded.pack_version,revision=excluded.revision,state=excluded.state,
 reviewer=excluded.reviewer,reason=excluded.reason,approver=excluded.approver,accreditation=excluded.accreditation
 WHERE programme_application.revision=excluded.revision-1`, a.Reference, d.Revision, a.taxpayer, a.Programme, a.Checklist, a.Digests, a.edition, a.Revision, a.State, d.Owner, a.reviewer, a.Reason, a.approver, a.Accreditation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "programme application changed concurrently")
	}
	state := programmeLocked
	if a.State == StateReturned {
		state = StateDraft
	}
	if d.State == state {
		return nil
	}
	tag, err = tx.Exec(ctx, `UPDATE party_application SET state=$3,updated_at=$4 WHERE reference=$1 AND revision=$2 AND state=$5`, d.Reference, d.Revision, state, now, d.State)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "programme application changed concurrently")
	}
	return err
}

func listProgrammes(ctx context.Context, tx pgx.Tx, owner, office string, segments []string) ([]programmeApplication, error) {
	rows, err := tx.Query(ctx, `SELECT a.reference,a.programme,a.checklist,a.digests,a.revision,a.state,a.reason,
 COALESCE(e.reference,''),COALESCE(to_char(e.valid_start,'YYYY-MM-DD'),''),
 COALESCE(to_char(e.valid_end-1,'YYYY-MM-DD'),'')
 FROM programme_application a JOIN taxpayer t ON t.reference=a.taxpayer
 JOIN party p ON p.reference=t.party LEFT JOIN accreditation_exemption e ON e.reference=a.accreditation
 WHERE ($1<>'' AND a.submitter=$1 AND p.owner=$1) OR
 ($2<>'' AND a.state IN ('submitted','reviewed') AND p.office=$2 AND `+store.AssignmentSegmentSQL+`=ANY($3))
 ORDER BY a.reference`, owner, office, segments)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (programmeApplication, error) {
		var a programmeApplication
		err := row.Scan(&a.Reference, &a.Programme, &a.Checklist, &a.Digests, &a.Revision, &a.State, &a.Reason, &a.Accreditation, &a.ApprovedOn, &a.ValidThrough)
		return a, err
	})
}
