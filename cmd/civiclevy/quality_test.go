package main

import "testing"

func TestSharedCompanyOneHighFindingAndAnonymousExport(t *testing.T) {
	t.Parallel()
	url := migratedDatabaseURL(t, `
 INSERT INTO party_application(reference,kind,purpose,state,source,maker,office,pack_version,revision,created_at,updated_at,lineage)
 SELECT 'app'||n,'organisation','full','draft','assisted','maker','A','v',1,now(),now(),'line'||n FROM generate_series(1,2) n;
 INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 SELECT 'p'||n,'app'||n,'organisation','A','v',1,'Name'||n,now(),now() FROM generate_series(1,2) n;
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 SELECT reference,1,'{"company_number":"shared","contact":{"phone":"123"},"addresses":[{"first_line":"Road"}]}',now() FROM party;
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('r1','p1','000000012',current_date,'active',now()),('r2','p2','000000061',current_date,'active',now());`)
	const counts = `{"examined":2,"truncated":false,"counts":{"uniqueness":{"company_number":1}}`
	assertRegisterReport(t, url, "quality", "maker-a", "register-quality", counts+"}")
	assertRegisterReport(t, url, "quality?details=true", "auditor-a", "", counts+`,"findings":[{"dimension":"uniqueness","field":"company_number","severity":"high","references":["r1","r2"]}]}`)
	assertRegisterReport(t, url, "quality?details=true", "maker-b", "", `{"examined":0,"truncated":false,"counts":{}}`)
}

func TestQualityCapExamines500Of800AndReportsTruncation(t *testing.T) {
	t.Parallel()
	url := migratedDatabaseURL(t, `
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 SELECT 'r'||n,'p'||n,'bad'||n,current_date,'dormant',now() FROM generate_series(1,800) n;`)
	assertRegisterReport(t, url, "quality", "maker-a", "register-quality", `{"examined":500,"truncated":true,"counts":{"completeness":{"name":500,"contact":500,"address":500},"validity":{"tin":500}}}`)
}
