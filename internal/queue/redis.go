package queue

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

type Event struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	TaskID  string         `json:"task_id,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

type RedisQueue struct {
	client *redis.Client
	stream string
	group  string
}

var ackScript = redis.NewScript(`
local acked = redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
redis.call('HDEL', KEYS[2], ARGV[2])
return acked
`)

var publishScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[2], ARGV[1])
if existing then return existing end
local id = redis.call('XADD', KEYS[1], '*', 'type', ARGV[2], 'task_id', ARGV[3], 'payload', ARGV[4], 'outbox_id', ARGV[1])
redis.call('HSET', KEYS[2], ARGV[1], id)
redis.call('EXPIRE', KEYS[2], 2592000)
return id
`)

var deadLetterScript = redis.NewScript(`
local marker = redis.call('HGET', KEYS[4], ARGV[2])
if marker then
  redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
  redis.call('HDEL', KEYS[3], ARGV[2])
  return 0
end
local id = redis.call('XADD', KEYS[2], '*',
  'source_id', ARGV[2], 'type', ARGV[3], 'task_id', ARGV[4],
  'payload', ARGV[5], 'reason', ARGV[6])
redis.call('HSET', KEYS[4], ARGV[2], id)
redis.call('EXPIRE', KEYS[4], 2592000)
redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
redis.call('HDEL', KEYS[3], ARGV[2])
return 1
`)

func NewRedisQueue(client *redis.Client, stream, group string) (*RedisQueue, error) {
	if client == nil {
		return nil, errors.New("redis client is required")
	}
	if stream == "" || group == "" {
		return nil, errors.New("redis stream and group are required")
	}
	return &RedisQueue{client: client, stream: stream, group: group}, nil
}

func (q *RedisQueue) EnsureGroup(ctx context.Context) error {
	err := q.client.XGroupCreateMkStream(ctx, q.stream, q.group, "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		return err
	}
	return nil
}

func (q *RedisQueue) Publish(ctx context.Context, event Event) (string, error) {
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		return "", err
	}
	// Do not trim an active work stream on write: approximate MAXLEN can evict
	// pending entries and silently lose tasks. Retention must be managed by an
	// ack-aware maintenance job, separately from publishing.
	if event.ID == "" {
		return q.client.XAdd(ctx, &redis.XAddArgs{Stream: q.stream, Values: map[string]any{"type": event.Type, "task_id": event.TaskID, "payload": string(payload)}}).Result()
	}
	return publishScript.Run(ctx, q.client, []string{q.stream, q.stream + ":outbox-published"}, event.ID, event.Type, event.TaskID, string(payload)).Text()
}

func (q *RedisQueue) Consume(ctx context.Context, consumer string, count int64, block time.Duration) ([]Event, error) {
	if count <= 0 {
		count = 1
	}
	streams, err := q.client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: q.group, Consumer: consumer, Streams: []string{q.stream, ">"}, Count: count, Block: block}).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	return decodeStreams(streams), nil
}

func (q *RedisQueue) Ack(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	for _, id := range ids {
		if err := ackScript.Run(ctx, q.client, []string{q.stream, q.retryHash()}, q.group, id).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (q *RedisQueue) retryHash() string { return q.stream + ":retry-delays" }

func (q *RedisQueue) SetRetryDelay(ctx context.Context, id string, delay time.Duration) error {
	if id == "" || delay <= 0 {
		return errors.New("event ID and positive retry delay are required")
	}
	if delay > 7*24*time.Hour {
		delay = 7 * 24 * time.Hour
	}
	if err := q.client.HSet(ctx, q.retryHash(), id, delay.Milliseconds()).Err(); err != nil {
		return err
	}
	return q.client.Expire(ctx, q.retryHash(), 8*24*time.Hour).Err()
}

// PendingAttempts returns Redis' delivery count for a message. It is used to
// bound retries so an unprocessable event cannot remain pending forever.
func (q *RedisQueue) PendingAttempts(ctx context.Context, id string) (int64, error) {
	if id == "" {
		return 0, errors.New("message ID is required")
	}
	entries, err := q.client.XPendingExt(ctx, &redis.XPendingExtArgs{Stream: q.stream, Group: q.group, Start: id, End: id, Count: 1}).Result()
	if err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, nil
	}
	return entries[0].RetryCount, nil
}

// DeadLetter preserves the original event and reason before acknowledging the
// source message. A failed acknowledgement leaves the source pending and is
// therefore safe to retry; a successful acknowledgement makes the DLQ the
// durable handoff point for operator inspection.
func (q *RedisQueue) DeadLetter(ctx context.Context, event Event, reason string) error {
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		return err
	}
	deadStream := q.stream + ":dead-letter"
	_, err = deadLetterScript.Run(ctx, q.client, []string{q.stream, deadStream, q.retryHash(), q.stream + ":dead-lettered"}, q.group, event.ID, event.Type, event.TaskID, string(payload), reason).Result()
	return err
}

func (q *RedisQueue) AutoClaim(ctx context.Context, consumer string, minIdle time.Duration, start string, count int64) ([]Event, string, error) {
	if count <= 0 {
		count = 10
	}
	if minIdle <= 0 {
		minIdle = time.Minute
	}
	if start == "" || start == "0-0" {
		start = "-"
	}
	limit := count * 10
	if limit < 100 {
		limit = 100
	}
	pending, err := q.client.XPendingExt(ctx, &redis.XPendingExtArgs{Stream: q.stream, Group: q.group, Start: start, End: "+", Count: limit}).Result()
	if err != nil {
		return nil, "", err
	}
	if len(pending) == 0 {
		return nil, "0-0", nil
	}
	next := "0-0"
	if int64(len(pending)) == limit {
		next = "(" + pending[len(pending)-1].ID
	}
	var recovered []redis.XMessage
	for _, item := range pending {
		delay := pendingRetryDelay(minIdle, item.RetryCount, item.ID)
		providerDelay, delayErr := q.client.HGet(ctx, q.retryHash(), item.ID).Int64()
		if delayErr != nil && !errors.Is(delayErr, redis.Nil) {
			return decodeMessages(recovered), next, delayErr
		}
		if providerDelay > delay.Milliseconds() {
			delay = time.Duration(providerDelay) * time.Millisecond
		}
		if item.Idle < delay {
			continue
		}
		claimed, claimErr := q.client.XClaim(ctx, &redis.XClaimArgs{Stream: q.stream, Group: q.group, Consumer: consumer, MinIdle: delay, Messages: []string{item.ID}}).Result()
		if claimErr != nil {
			return decodeMessages(recovered), next, claimErr
		}
		recovered = append(recovered, claimed...)
		if int64(len(recovered)) >= count {
			break
		}
	}
	return decodeMessages(recovered), next, nil
}

func pendingRetryDelay(base time.Duration, attempts int64, id string) time.Duration {
	if base <= 0 {
		base = time.Minute
	}
	if attempts < 1 {
		attempts = 1
	}
	exponent := math.Min(float64(attempts-1), 8)
	delay := time.Duration(float64(base) * math.Pow(2, exponent))
	const maximum = 30 * time.Minute
	if delay > maximum {
		delay = maximum
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	jitter := delay / 4
	if jitter > 0 {
		delay += time.Duration(h.Sum64() % uint64(jitter))
	}
	if delay > maximum {
		delay = maximum
	}
	return delay
}

func decodeStreams(streams []redis.XStream) []Event {
	out := []Event{}
	for _, stream := range streams {
		out = append(out, decodeMessages(stream.Messages)...)
	}
	return out
}
func decodeMessages(messages []redis.XMessage) []Event {
	out := make([]Event, 0, len(messages))
	for _, message := range messages {
		event := Event{ID: message.ID}
		if value, ok := message.Values["type"].(string); ok {
			event.Type = value
		}
		if value, ok := message.Values["task_id"].(string); ok {
			event.TaskID = value
		}
		if value, ok := message.Values["payload"].(string); ok {
			_ = json.Unmarshal([]byte(value), &event.Payload)
		}
		out = append(out, event)
	}
	return out
}
