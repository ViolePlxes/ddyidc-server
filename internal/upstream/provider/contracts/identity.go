package contracts

import "time"

// StringIdentityProvider is implemented by adapters whose upstream identifiers are
// not decimal integers.
//
// The platform stores the upstream identifier verbatim in
// instance.hosts.upstream_instance_id, but the historical InstanceProvider contract
// carries it as an int64. A caller that cannot parse the stored value as a positive
// integer must prefer these methods when the adapter implements them, so numeric
// adapters (and every row already stored for them) keep working exactly as before
// while a supplier such as 快快云 ("kk-…") stays reachable.
//
// Implementations must keep the two families equivalent: the numeric methods are
// the decimal spellings of the same operations.
type StringIdentityProvider interface {
	GetInstanceDetailByID(instanceID string) (*InstanceDetail, error)
	GetInstanceStatusByID(instanceID string) (string, error)
	ExecuteInstanceActionByID(instanceID string, input InstanceActionInput) (*InstanceActionResult, error)
	GetInstanceMonitorByID(instanceID string, start, end time.Time) (*InstanceMonitor, error)
}

// StringRenewalProvider is the string-identity form of RenewalProvider. The same
// rules apply: the quote never charges, the synthetic invoice never charges, and
// only PayRenewalInvoice spends money.
type StringRenewalProvider interface {
	RenewalQuotesByID(instanceID string) ([]RenewalQuote, error)
	CreateRenewalInvoiceByID(instanceID string, cycle string, duration int64) (string, string, error)
}
