package transport

import "errors"

// PostgresPoolSize reads the optional connection cap without expanding the Config
// interface. Two connections must remain available outside the inbox for
// claiming, lease renewal and settlement.
func PostgresPoolSize(cfg Config) (int, error) {
	provider, ok := cfg.(interface{ GetPostgresMaxOpenConns() int })
	if !ok {
		return 0, nil
	}
	size := provider.GetPostgresMaxOpenConns()
	if size != 0 && (size < 3 || size > 1024) {
		return 0, errors.New("postgres: PostgresMaxOpenConns must be 0 (default) or between 3 and 1024")
	}
	return size, nil
}
