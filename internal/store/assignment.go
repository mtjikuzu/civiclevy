package store

// AssignmentSegmentSQL reads the effective boundary of party p. Recommendations
// do not change access until acceptance writes the new service group.
const AssignmentSegmentSQL = `COALESCE(NULLIF(p.service_group,''),
 (SELECT CASE WHEN d.service_group='hnwi' THEN d.service_group ELSE d.size END
 FROM segmentation_decision d WHERE d.party=p.reference AND d.size<>''
 ORDER BY d.profile_revision,d.id LIMIT 1),'')`

// ApplicationAssignmentSQL uses the live party assignment for linked applications.
const ApplicationAssignmentSQL = `COALESCE(p.office,a.office),` + AssignmentSegmentSQL
