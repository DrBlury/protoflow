// Package awssettings checks the explicit settings shared by offline
// configuration validation and the built-in SNS/SQS transport.
package awssettings

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// StaticKeys rejects incomplete credentials before the SDK can fall back to
// a different identity. An empty pair selects the SDK credential chain.
func StaticKeys(accessKey, secretKey string) error {
	if (accessKey == "") != (secretKey == "") {
		return errors.New("aws: set both static credential fields or leave both empty to use SDK credentials")
	}
	return nil
}

// Endpoint validates an optional override without contacting the destination.
func Endpoint(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	// Parser errors can contain the entire input, including credentials.
	invalid := errors.New("aws: endpoint must be an absolute HTTP or HTTPS URL without user info, query or fragment")
	parsedURL, err := url.Parse(raw)
	if err != nil || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") ||
		parsedURL.Hostname() == "" || parsedURL.User != nil || strings.ContainsAny(raw, "?#") ||
		strings.HasSuffix(parsedURL.Host, ":") {
		return nil, invalid
	}
	if port := parsedURL.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, invalid
		}
	}
	return parsedURL, nil
}
