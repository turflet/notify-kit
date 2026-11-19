package notification

// DueDelivery is a delivery that is due for (re)publishing together with
// the priority of its notification.
type DueDelivery struct {
	Delivery *NotificationDelivery
	Priority NotificationPriority
}
