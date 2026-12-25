package paper

// Staff roles that operate the paper channel.
const (
	RoleIntakeOfficer     = "intake_officer"
	RoleDispatchOfficer   = "dispatch_officer"
	RoleCaptureOfficer    = "capture_officer"
	RoleCaptureSupervisor = "capture_supervisor"
)

// OfficerRoles returns the paper channel staff roles in ascending code order.
func OfficerRoles() []string {
	return []string{
		RoleCaptureOfficer,
		RoleCaptureSupervisor,
		RoleDispatchOfficer,
		RoleIntakeOfficer,
	}
}
