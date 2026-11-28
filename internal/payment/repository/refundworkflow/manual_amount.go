package refundworkflow

import balance "ddyidc/internal/billing/balance"

// SelectAmount applies an audited manual order decision without changing the daily estimate.
func SelectAmount(calc Calculation, mode, amount string) (Calculation, error) {
	switch mode {
	case "", "daily":
	case "full":
		calc = redistributeRefund(calc, calc.Paid)
		calc.Policy = "IDC_MANUAL_FULL_BALANCE_V1"
	case "custom":
		value, err := balance.ParseMoney(amount)
		if err != nil || value <= 0 || value > calc.Paid {
			return calc, ErrInput
		}
		calc = redistributeRefund(calc, value)
		calc.Policy = "IDC_MANUAL_CUSTOM_BALANCE_V1"
	default:
		return calc, ErrInput
	}
	return calc, nil
}

// redistributeRefund keeps every period's share in line with the chosen total.
// The credit uses Calculation.Refund while the invoice settlement and the order
// split read Periods[].Refund; leaving them out of step credited 28.60 while the
// invoice recorded the untouched daily estimate.
func redistributeRefund(calc Calculation, total balance.Money) Calculation {
	if len(calc.Periods) == 0 {
		calc.Refund = total
		return calc
	}
	var daily balance.Money
	for _, period := range calc.Periods {
		daily += period.Refund
	}
	if daily <= 0 {
		// Nothing was refundable per day (fully used period); the manual decision
		// still stands, so give the whole amount to the first period.
		for index := range calc.Periods {
			calc.Periods[index].Refund = 0
		}
		calc.Periods[0].Refund = total
		calc.Refund = total
		return calc
	}
	var allocated balance.Money
	for index := range calc.Periods {
		share := proportion(total, calc.Periods[index].Refund, daily)
		if index == len(calc.Periods)-1 {
			share = total - allocated
		}
		calc.Periods[index].Refund = share
		allocated += share
	}
	calc.Refund = total
	return calc
}
