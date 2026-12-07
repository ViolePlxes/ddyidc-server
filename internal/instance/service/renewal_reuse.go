package instance

// A renewal may be reused instead of replaced while the price stays inside this tolerance.
// Tencent Cloud and 智简魔方 both keep the customer on the existing order for small drifts.
const renewalReuseTolerancePercent = 5

func withinRenewalReuseTolerance(previousAmount, newAmount int64) bool {
	if previousAmount <= 0 || newAmount <= 0 {
		return previousAmount == newAmount
	}
	diff := previousAmount - newAmount
	if diff < 0 {
		diff = -diff
	}
	return diff*100 <= newAmount*renewalReuseTolerancePercent
}
