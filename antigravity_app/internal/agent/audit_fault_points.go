package agent

// Only in-process test code installs this hook; it has no environment, model,
// provider or UI activation surface. Fault tests install it in their child only.
var auditOperationFaultHook func(string)

func auditOperationFault(point string) {
	if auditOperationFaultHook != nil {
		auditOperationFaultHook(point)
	}
}
