package protoflow

import "github.com/drblury/protoflow/transport/postgres"

// SubscriptionTopic returns the physical queue to consume for a named
// PostgreSQL subscription. Declare the names in PostgresSubscriptions
// before traffic starts. Continue publishing to the original topic.
func SubscriptionTopic(topic, name string) (string, error) {
	return postgres.SubscriptionTopic(topic, name)
}

// SplitSubscriptionTopic maps a physical input back to its source and name.
// It recognizes the naming convention without checking the database.
func SplitSubscriptionTopic(queue string) (topic, name string, ok bool) {
	return postgres.SplitSubscriptionTopic(queue)
}
