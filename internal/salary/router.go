package salary

import "github.com/go-chi/chi/v5"

func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Route("/salary", h.registerSalaryRoutes)
}

func (h *Handler) registerSalaryRoutes(r chi.Router) {
	r.Delete(`/{employeeID:^\d+}/static-components/{id:^\d+}`, h.DeleteStaticComponent)
	r.Get(`/{employeeID:^\d+}/static-components`, h.GetEmployeeStaticComponents)
	r.Post(`/{employeeID:^\d+}/static-components`, h.CreateStaticComponent)

	r.Post(`/{month:20\d{2}-\d{2}}/additional-components/bulk`, h.BulkCreateAdditionalComponents)
	r.Delete(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/additional-components/{id:^\d+}`, h.DeleteAdditionalComponent)
	r.Get(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/additional-components`, h.GetEmployeeAdditionalComponents)
	r.Post(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/additional-components`, h.CreateAdditionalComponent)

	r.Delete(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/extra-infos/{id:^\d+}`, h.DeleteExtraInfo)
	r.Get(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/extra-infos`, h.GetEmployeeExtraInfos)
	r.Post(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}/extra-infos`, h.CreateExtraInfo)

	r.Get(`/{month:20\d{2}-\d{2}}/{employeeID:^\d+}`, h.GetSalary)

	r.Get(`/{month:20\d{2}-\d{2}}/employee-debts`, h.GetEmployeeDebts)
	r.Post(`/{month:20\d{2}-\d{2}}/employee-debts`, h.SaveEmployeeDebts)

	r.Get(`/snapshots/slips.zip`, h.GetSnapshotSlipsZip)
	r.Get(`/snapshots/bifast/preview`, h.GetBIFASTPreview)
	r.Post(`/snapshots/bifast.txt`, h.PostBIFASTFile)
	r.Get(`/snapshots/{id:^\d+}/pdf`, h.GetSnapshotSlipPDF)
	r.Get(`/snapshots/{id:^\d+}/journal`, h.GetSnapshotJournal)
	r.Post(`/snapshots/{id:^\d+}/journal`, h.PostSnapshotJournal)
	r.Get(`/snapshots/{id:^\d+}`, h.GetSnapshot)
	r.Get(`/snapshots`, h.GetSnapshots)
	r.Post(`/snapshots`, h.CreateSnapshot)
	r.Delete(`/snapshots/{id:^\d+}`, h.DeleteSnapshot)

	// Converted leave lives under /salary, which only ADMIN can reach, never
	// under /attendances/quotas, which STAFF can read.
	r.Get(`/leave-conversions`, h.GetLeaveConversions)
	r.Post(`/leave-conversions`, h.CreateLeaveConversions)
	r.Delete(`/leave-conversions/{id:^\d+}`, h.DeleteLeaveConversion)

	// Bank accounts are personal data: they live under /salary, which only
	// ADMIN can reach, never under /employees, which STAFF can read.
	r.Get(`/bank-accounts`, h.GetBankAccounts)
	r.Get(`/bank-accounts/{employeeID:^\d+}`, h.GetBankAccount)
	r.Put(`/bank-accounts/{employeeID:^\d+}`, h.PutBankAccount)
	r.Delete(`/bank-accounts/{employeeID:^\d+}`, h.DeleteBankAccount)

	r.Get(`/bifast/participants`, h.GetBIFASTParticipants)
}
