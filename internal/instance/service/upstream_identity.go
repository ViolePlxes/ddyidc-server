package instance

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

// Upstream host identity.
//
// The platform stores the supplier's own identifier verbatim in
// instance.hosts.upstream_instance_id. Numeric adapters (智简魔方, 西部数码) use a
// decimal identifier and every historical row keeps working through the int64
// contract. Adapters whose identifier is not a decimal integer (快快云 issues
// "kk-…") publish the same operations through contracts.StringIdentityProvider, and
// these helpers route each call to the right form.
//
// A stored value that is not a positive integer is never silently turned into 0:
// doing so used to make every read fail with a generic upstream error.

// errIdentityUnsupported explains a call that no adapter form can serve.
var errIdentityUnsupported = errors.New("该对接能力尚未支持此实例标识")

func numericHostID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// validInstanceIdentity accepts every shape a supplier prints as an instance id:
// plain numbers (most suppliers) and prefixed identifiers such as "kk-3f…".
// The supplier call is what proves the id exists; this only rejects empty or
// obviously malformed input before a network round trip.
func validInstanceIdentity(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 64 {
		return false
	}
	for index := 0; index < len(raw); index++ {
		character := raw[index]
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == '-', character == '_', character == '.', character == ':':
			continue
		default:
			return false
		}
	}
	return true
}

func hostDetail(p contracts.InstanceProvider, upstreamID string) (*contracts.InstanceDetail, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.GetInstanceDetail(id)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return nil, errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringIdentityProvider); ok {
		return adapter.GetInstanceDetailByID(strings.TrimSpace(upstreamID))
	}
	return nil, errIdentityUnsupported
}

func hostStatus(p contracts.InstanceProvider, upstreamID string) (string, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.GetInstanceStatus(id)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return "", errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringIdentityProvider); ok {
		return adapter.GetInstanceStatusByID(strings.TrimSpace(upstreamID))
	}
	return "", errIdentityUnsupported
}

func hostAction(p contracts.InstanceProvider, upstreamID string, input contracts.InstanceActionInput) (*contracts.InstanceActionResult, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.ExecuteInstanceAction(id, input)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return nil, errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringIdentityProvider); ok {
		return adapter.ExecuteInstanceActionByID(strings.TrimSpace(upstreamID), input)
	}
	return nil, errIdentityUnsupported
}

func hostMonitor(p contracts.InstanceProvider, upstreamID string, start, end time.Time) (*contracts.InstanceMonitor, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.GetInstanceMonitor(id, start, end)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return nil, errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringIdentityProvider); ok {
		return adapter.GetInstanceMonitorByID(strings.TrimSpace(upstreamID), start, end)
	}
	return nil, errIdentityUnsupported
}

func hostRenewalQuotes(p contracts.RenewalProvider, upstreamID string) ([]contracts.RenewalQuote, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.RenewalQuotes(id)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return nil, errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringRenewalProvider); ok {
		return adapter.RenewalQuotesByID(strings.TrimSpace(upstreamID))
	}
	return nil, errIdentityUnsupported
}

func hostCreateRenewalInvoice(p contracts.RenewalProvider, upstreamID, cycle string, duration int64) (string, string, error) {
	if id, ok := numericHostID(upstreamID); ok {
		return p.CreateRenewalInvoice(id, cycle, duration)
	}
	if strings.TrimSpace(upstreamID) == "" {
		return "", "", errors.New("实例尚未绑定上游标识")
	}
	if adapter, ok := p.(contracts.StringRenewalProvider); ok {
		return adapter.CreateRenewalInvoiceByID(strings.TrimSpace(upstreamID), cycle, duration)
	}
	return "", "", errIdentityUnsupported
}
