package transport

import "testing"

type automaticSQLConfig struct{ Config }
type limitedSQLConfig struct {
	Config
	deliveries int
}

func (c limitedSQLConfig) GetSQLMaxDeliver() int { return c.deliveries }

func TestSQLDeliveryLimit(t *testing.T) {
	if got, err := SQLDeliveryLimit(automaticSQLConfig{}); err != nil || got != 0 {
		t.Fatal("configuration without optional getter must keep transport defaults")
	}
	for _, limit := range []int{-1, 0, 1, 2, 16, 17} {
		got, err := SQLDeliveryLimit(limitedSQLConfig{deliveries: limit})
		if limit < 0 || limit > 16 {
			if err == nil {
				t.Errorf("accepted limit %d", limit)
			}
			continue
		}
		if got != limit || err != nil {
			t.Errorf("got %d %v for limit %d", got, err, limit)
		}
	}
}
