package notification

// DueDelivery is a delivery that must be republished together with
// the priority of its notification.
type DueDelivery struct {
	Delivery *NotificationDelivery
	Priority NotificationPriority
}
