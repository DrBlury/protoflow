package transport

import "errors"

// SQLDeliveryLimit reads the optional number of deliveries allowed before
// a native SQL subscriber moves a negatively acknowledged row to dead
// letters. Zero retains the transport default. The limit includes the first
// delivery. Retries inside a handler and expired leases are independent.
//
// Keep this extension optional so existing Config implementations still
// satisfy the transport interface. Bound PostgreSQL's exponential backoff.
func SQLDeliveryLimit(cfg Config) (int, error) {
	opts, ok := cfg.(interface{ GetSQLMaxDeliver() int })
	if !ok {
		return 0, nil
	}
	n := opts.GetSQLMaxDeliver()
	if n < 0 || n > 16 {
		return 0, errors.New("SQLMaxDeliver must be 0 for automatic selection or 1 to 16 total deliveries")
	}
	return n, nil
}
