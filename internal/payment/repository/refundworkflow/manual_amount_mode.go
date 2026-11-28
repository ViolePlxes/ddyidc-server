package refundworkflow

// manualAmountAllowed reports whether this review may override the daily
// estimate with a chosen amount.
//
// A manual amount is only meaningful for an order-level refund, or for a machine
// refund that the operator explicitly settles with a direct balance credit. The
// earlier condition read `req.Source != "order" || machine && …`, which is
// always true for an instance-source application, so the direct-balance dialog
// rejected every custom amount with ErrInput.
func manualAmountAllowed(source string, machine bool, intentAction, mode string) bool {
	if mode == "" || mode == "daily" {
		return true
	}
	if source == "order" {
		return true
	}
	return machine && intentAction == "direct_balance"
}
