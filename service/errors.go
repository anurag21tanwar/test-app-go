package service

import "errors"

// Domain-level sentinel errors. Handlers depend on these — never on repository errors directly.
var (
	ErrBookNotFound        = errors.New("book not found")
	ErrBookHasActiveLoans  = errors.New("book has active loans and cannot be deleted")
	ErrNoStock             = errors.New("no copies available for loan")
	ErrDuplicateLoan       = errors.New("user already has an active loan for this book")
	ErrLoanNotFound        = errors.New("no active loan found")
	ErrLoanAlreadyExtended = errors.New("loan has already been extended once")
	ErrStockRestoreFailed  = errors.New("loan deleted but stock could not be restored")
)
