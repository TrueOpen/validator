package types

// FreezeCausesMax is the number of open causes a freeze lists.
const FreezeCausesMax = 64

// V1DeadlineWorkerPay is the kind of a V1DeadlineRetryState whose item is a Worker that
// could not be paid.
const V1DeadlineWorkerPay = uint32(10)

// OrderPayFinal reports a status that an order does not leave any more.
func OrderPayFinal(status OrderPayStatusV1) bool {
	switch status {
	case OrderPayStatusV1_ORDER_PAY_STATUS_V1_PAID,
		OrderPayStatusV1_ORDER_PAY_STATUS_V1_REFUNDED,
		OrderPayStatusV1_ORDER_PAY_STATUS_V1_FORFEITED:
		return true
	}
	return false
}
