package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/ThreeDotsLabs/watermill/message"
)

const subscriptionDDL = `CREATE TABLE IF NOT EXISTS %[1]s.subscriptions (
 topic text NOT NULL,
 subscription text NOT NULL,
 queue_name text NOT NULL UNIQUE,
 created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 PRIMARY KEY(topic,subscription)
);`

const subscriptionSegment = ".pfsub."

var (
	sourcePattern       = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	subscriptionPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
)

// SubscriptionTopic returns the input used by the members of a named
// subscription. Publish to the original topic. Each name gets a separate
// durable delivery, while replicas of one name share its queue.
func SubscriptionTopic(topic, name string) (string, error) {
	if IsClockTopic(topic) || !sourcePattern.MatchString(topic) || strings.Contains(topic+".", subscriptionSegment) ||
		!subscriptionPattern.MatchString(name) || name == "pfsub" || len(topic)+len(subscriptionSegment)+len(name) > 255 {
		return "", errors.New("postgres: use a dotted source topic and a lowercase subscription name (1–63 letters, digits, _ or -, starting with a letter). Reserve .pfsub. and keep the combined queue within 255 bytes")
	}
	return topic + subscriptionSegment + name, nil
}

// SplitSubscriptionTopic parses a queue name. It does not consult the database.
func SplitSubscriptionTopic(queue string) (topic, name string, ok bool) {
	topic, name, found := strings.Cut(queue, subscriptionSegment)
	if !found {
		return "", "", false
	}
	if expected, err := SubscriptionTopic(topic, name); err != nil || expected != queue {
		return "", "", false
	}
	return topic, name, true
}

// EnsureSubscriptions declares additive subscriptions for future messages.
// Declare the full set before admitting traffic. Uninstalling an application
// never removes a subscription or discards its pending work. A declaration
// cannot silently adopt a legacy queue containing pending or dead messages.
func (t *Transport) EnsureSubscriptions(ctx context.Context, routes map[string][]string) error {
	if len(routes) == 0 {
		return nil
	}
	tx, err := (TransactionTimeouts{}).BeginWrite(ctx, t.db, sql.LevelReadCommitted)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, topic := range slices.Sorted(maps.Keys(routes)) {
		names := routes[topic]
		if len(names) == 0 || len(names) > 64 {
			return errors.New("postgres: provide 1 to 64 subscriptions per source topic")
		}
		if err := t.ensureTopic(ctx, tx, topic, names); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Take the exclusive lock only when adding a subscription. Existing replicas
// can start concurrently. The writer's shared lock lasts through publication,
// so READ COMMITTED never takes a stale snapshot on a catalog change.
func (t *Transport) ensureTopic(ctx context.Context, tx *sql.Tx, topic string, names []string) error {
	expected := make(map[string]string, len(names))
	for _, name := range names {
		queue, err := SubscriptionTopic(topic, name)
		if err != nil {
			return err
		}
		if _, ok := expected[name]; ok {
			return errors.New("postgres: duplicate subscription")
		}
		expected[name] = queue
	}
	for _, name := range names {
		ok, err := t.hasSubscription(ctx, tx, topic, name, expected[name])
		if err != nil {
			return err
		}
		if !ok {
			return t.addSubscriptions(ctx, tx, topic, expected)
		}
	}
	return nil
}

func (t *Transport) hasSubscription(ctx context.Context, tx *sql.Tx, topic, name, queue string) (bool, error) {
	// #nosec G201 -- newTransport validates the schema.
	q := fmt.Sprintf("SELECT queue_name FROM %s.subscriptions WHERE topic=$1 AND subscription=$2", t.config.SchemaName)
	var stored string
	err := tx.QueryRowContext(ctx, q, topic, name).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored != queue {
		return false, errors.New("postgres: incompatible stored subscription")
	}
	return true, nil
}

func (t *Transport) addSubscriptions(ctx context.Context, tx *sql.Tx, topic string, expected map[string]string) error {
	if _, err := tx.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_xact_lock(713611905,pg_catalog.hashtext($1))", topic); err != nil {
		return err
	}
	// #nosec G201 -- identifier validated at startup.
	q := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %[1]s.messages WHERE topic IN ($1,$2))
 OR EXISTS(SELECT 1 FROM %[1]s.dead_letter_queue WHERE original_topic IN ($1,$2))`, t.config.SchemaName)
	// #nosec G201 -- identifier validated at startup.
	insert := fmt.Sprintf("INSERT INTO %s.subscriptions(topic,subscription,queue_name) VALUES($1,$2,$3) RETURNING queue_name", t.config.SchemaName)
	for _, name := range slices.Sorted(maps.Keys(expected)) {
		queue := expected[name]
		ok, err := t.hasSubscription(ctx, tx, topic, name, queue)
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		var occupied bool
		if err = tx.QueryRowContext(ctx, q, topic, queue).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return fmt.Errorf("postgres: drain pending and dead deliveries for %q and %q before adding a subscription", topic, queue)
		}
		var inserted string
		if err = tx.QueryRowContext(ctx, insert, topic, name, queue).Scan(&inserted); err != nil {
			return err
		}
		if inserted != queue {
			return errors.New("postgres: unexpected stored queue")
		}
	}
	// #nosec G201 -- identifier validated at startup.
	countQ := fmt.Sprintf("SELECT count(*) FROM %s.subscriptions WHERE topic=$1", t.config.SchemaName)
	var count int
	if err := tx.QueryRowContext(ctx, countQ, topic).Scan(&count); err != nil {
		return err
	}
	if count > 64 {
		return errors.New("postgres: maximum of 64 subscriptions per topic")
	}
	return nil
}

type destination struct{ name, queue string }

func (t *Transport) targets(ctx context.Context, tx *sql.Tx, topic string) ([]destination, error) {
	if IsClockTopic(topic) {
		return nil, errors.New("postgres: pf.clock. is reserved for workflow deadlines")
	}
	if strings.Contains(topic, subscriptionSegment) {
		return nil, errors.New("postgres: publish to the source topic, .pfsub. is reserved for subscriptions")
	}
	// Avoid races with the first declaration. The following SELECT gets a new
	// snapshot after the shared advisory lock has been acquired.
	if _, err := tx.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_xact_lock_shared(713611905,pg_catalog.hashtext($1))", topic); err != nil {
		return nil, err
	}
	// #nosec G201 -- newTransport validates the schema.
	q := fmt.Sprintf("SELECT subscription,queue_name FROM %s.subscriptions WHERE topic=$1 ORDER BY subscription LIMIT 65", t.config.SchemaName)
	rows, err := tx.QueryContext(ctx, q, topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []destination
	for rows.Next() {
		var d destination
		if err := rows.Scan(&d.name, &d.queue); err != nil {
			return nil, err
		}
		want, err := SubscriptionTopic(topic, d.name)
		if err != nil || want != d.queue || len(targets) == 64 {
			return nil, errors.New("postgres: invalid subscription catalog")
		}
		targets = append(targets, d)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return []destination{{queue: topic}}, nil
	}
	return targets, nil
}

// PreviewSubscription creates an isolated in-memory copy with the same
// identity and lineage as a queue delivery. Use this for local testing only.
// Publish the original message to the logical topic in a running service.
func PreviewSubscription(source, subscription string, original *message.Message) (*message.Message, error) {
	if _, err := SubscriptionTopic(source, subscription); err != nil {
		return nil, err
	}
	if original == nil || original.UUID == "" {
		return nil, errors.New("postgres: subscription preview requires a message with an ID")
	}
	out := (destination{name: subscription}).delivery(source, original)
	out.Payload = slices.Clone(out.Payload)
	return out, nil
}

func (d destination) delivery(source string, m *message.Message) *message.Message {
	if d.name == "" {
		return m
	}
	// A deterministic transport UUID survives publisher retries. Each queue
	// has an independent inbox, retry history and external delivery key.
	id := sha256.Sum256(fmt.Appendf(nil, "pf/sub/v1/%q/%q/%q", source, d.name, m.UUID))
	copy := message.NewMessage(fmt.Sprintf("pfs1_%x", id), m.Payload)
	for key, value := range m.Metadata {
		copy.Metadata.Set(key, value)
	}
	copy.Metadata.Set("pf_source_topic", source)
	copy.Metadata.Set("pf_source_id", m.UUID)
	copy.Metadata.Set("pf_subscription", d.name)
	return copy
}

func (t *Transport) validateInput(ctx context.Context, topic string) error {
	// #nosec G201 -- schema is validated, topic is a bound parameter.
	q := fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %[1]s.subscriptions WHERE topic=$1),EXISTS(SELECT 1 FROM %[1]s.subscriptions WHERE queue_name=$1)", t.config.SchemaName)
	var source, physical bool
	if err := t.db.QueryRowContext(ctx, q, topic).Scan(&source, &physical); err != nil {
		return err
	}
	if source {
		return errors.New("postgres: subscribe to a named queue for this topic")
	}
	if strings.Contains(topic, subscriptionSegment) && !physical {
		return errors.New("postgres: declare the named subscription before starting consumers")
	}
	return nil
}
