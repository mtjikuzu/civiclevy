package duplicate

import "testing"

func TestSharedChannelsKeepStrongestPolicyForOneHolder(t *testing.T) {
	t.Parallel()
	svc, st, pack := newTestService(t)
	ctx := t.Context()
	_, err := st.Exec(ctx, `INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 SELECT ref,'individual','full','submitted','self_service','test','A','EXAMPLE-1',1,$1,$1,ref FROM unnest(ARRAY['holder','proposed']) ref`, fixedInstant)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(ctx, `INSERT INTO party_application_version(application,revision,profile,recorded_at)
 SELECT reference,1,'{"channels":{"email":"email-index","phone":"phone-index"}}',$1 FROM party_application`, fixedInstant)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Reserve(ctx, reservationCommand("holder", 1, individualSubject("000000001", "Ada Lovelace")))
	if err != nil {
		t.Fatal(err)
	}
	cmd := screeningCommand("proposed", 1, individualSubject("000000009", "Grace Hopper"))
	pack.Contact.PhoneUniqueness = "off"
	first, err := svc.Screen(ctx, cmd)
	if err != nil || len(first.Candidates) != 1 || !first.Candidates[0].ContactSignal() {
		t.Fatalf("expected advisory email: %v %v", err, first)
	}
	pack.Contact.PhoneUniqueness = "blocking"
	second, err := svc.Screen(ctx, cmd)
	if err != nil || len(second.Candidates) != 1 || !second.Candidates[0].Blocks() || second.Candidates[0].Criterion != CriterionPhone {
		t.Fatalf("expected blocking phone: %v %v", err, second)
	}
}
