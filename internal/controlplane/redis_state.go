package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
	"github.com/redis/go-redis/v9"
)

// RedisPolicyState is a legacy Redis-only policy adapter retained for focused
// Redis integration tests. Production wiring must use RepositoryPolicyState:
// Redis loss/failover cannot be the authority for emergency execution controls.
//
// Deprecated: use RepositoryPolicyState.
type RedisPolicyState struct {
	client *redis.Client
	prefix string
}

func NewRedisPolicyState(client *redis.Client, prefix string) (*RedisPolicyState, error) {
	if client == nil {
		return nil, errors.New("redis client is required")
	}
	if prefix == "" {
		prefix = "kavachflow:policy"
	}
	return &RedisPolicyState{client: client, prefix: prefix}, nil
}

func (s *RedisPolicyState) GlobalKill() (bool, error) {
	value, err := s.client.Get(context.Background(), s.prefix+":kill").Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return value == "1", nil
}

func (s *RedisPolicyState) Version() (uint64, error) {
	value, err := s.client.Get(context.Background(), s.prefix+":version").Result()
	if errors.Is(err, redis.Nil) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	version, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, err
	}
	return version, nil
}

func (s *RedisPolicyState) SetGlobalKill(enabled bool) (uint64, error) {
	return s.SetGlobalKillWithAudit(context.Background(), enabled, platform.AuditEvent{ID: newID(), Actor: "system", Action: "control.global_kill_switch", Decision: "allow", Result: strconv.FormatBool(enabled), CreatedAt: time.Now().UTC()})
}

var setGlobalKillScript = redis.NewScript(`
local kill_type = redis.call('TYPE', KEYS[1]).ok
local version_type = redis.call('TYPE', KEYS[2]).ok
local stream_type = redis.call('TYPE', KEYS[3]).ok
if (kill_type ~= 'none' and kill_type ~= 'string') or
   (version_type ~= 'none' and version_type ~= 'string') or
   (stream_type ~= 'none' and stream_type ~= 'stream') then
  return redis.error_reply('KAVACHFLOW_POLICY_KEY_TYPE')
end
local current_version = redis.call('GET', KEYS[2])
if current_version and not string.match(current_version, '^%d+$') then
  return redis.error_reply('KAVACHFLOW_POLICY_VERSION_INVALID')
end
redis.call('SET', KEYS[1], ARGV[1])
local version = redis.call('INCR', KEYS[2])
redis.call('XADD', KEYS[3], '*', 'event_id', ARGV[2], 'event', ARGV[3])
return version
`)

var setAgentRevokedScript = redis.NewScript(`
local revoked_type = redis.call('TYPE', KEYS[1]).ok
local stream_type = redis.call('TYPE', KEYS[2]).ok
if (revoked_type ~= 'none' and revoked_type ~= 'string') or
   (stream_type ~= 'none' and stream_type ~= 'stream') then
  return redis.error_reply('KAVACHFLOW_POLICY_KEY_TYPE')
end
if ARGV[1] == '1' then
  redis.call('SET', KEYS[1], '1')
else
  redis.call('DEL', KEYS[1])
end
redis.call('XADD', KEYS[2], '*', 'event_id', ARGV[2], 'event', ARGV[3])
return 1
`)

func (s *RedisPolicyState) SetGlobalKillWithAudit(ctx context.Context, enabled bool, event platform.AuditEvent) (uint64, error) {
	value := "0"
	if enabled {
		value = "1"
	}
	if err := preparePolicyAudit(&event); err != nil {
		return 0, err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return 0, err
	}
	result, err := setGlobalKillScript.Run(ctx, s.client, []string{s.prefix + ":kill", s.prefix + ":version", s.AuditStream()}, value, event.ID, string(payload)).Int64()
	if err != nil {
		return 0, err
	}
	return uint64(result), nil
}

func (s *RedisPolicyState) AgentRevoked(agentID string) (bool, error) {
	if agentID == "" {
		return true, errors.New("agent ID is required")
	}
	value, err := s.client.Get(context.Background(), s.prefix+":agent-revoked:"+agentID).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return value == "1", nil
}

func (s *RedisPolicyState) SetAgentRevoked(agentID string, revoked bool) error {
	return s.SetAgentRevokedWithAudit(context.Background(), agentID, revoked, platform.AuditEvent{ID: newID(), Actor: "system", AgentID: agentID, Action: agentRevocationAction(revoked), Decision: "allow", Result: agentRevocationResult(revoked), CreatedAt: time.Now().UTC()})
}

func (s *RedisPolicyState) SetAgentRevokedWithAudit(ctx context.Context, agentID string, revoked bool, event platform.AuditEvent) error {
	if agentID == "" {
		return errors.New("agent ID is required")
	}
	if err := preparePolicyAudit(&event); err != nil {
		return err
	}
	event.AgentID = agentID
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	key := s.prefix + ":agent-revoked:" + agentID
	value := "0"
	if revoked {
		value = "1"
	}
	return setAgentRevokedScript.Run(ctx, s.client, []string{key, s.AuditStream()}, value, event.ID, string(payload)).Err()
}

func (s *RedisPolicyState) AuditStream() string { return s.prefix + ":audit-outbox" }

func preparePolicyAudit(event *platform.AuditEvent) error {
	if event.ID == "" {
		event.ID = newID()
	}
	if event.Actor == "" || event.Action == "" || event.Decision == "" {
		return errors.New("policy audit actor, action and decision are required")
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	return nil
}

func agentRevocationAction(revoked bool) string {
	if revoked {
		return "execution.agent.revoked"
	}
	return "execution.agent.restored"
}

func agentRevocationResult(revoked bool) string {
	if revoked {
		return "stopped"
	}
	return "enabled"
}

type RedisQuotaBackend struct {
	client *redis.Client
	prefix string
}

func NewRedisQuotaBackend(client *redis.Client, prefix string) (*RedisQuotaBackend, error) {
	if client == nil {
		return nil, errors.New("redis client is required")
	}
	if prefix == "" {
		prefix = "kavachflow:quota"
	}
	return &RedisQuotaBackend{client: client, prefix: prefix}, nil
}

var quotaScript = redis.NewScript(`
local requests = redis.call('INCR', KEYS[1])
local tokens = redis.call('INCRBY', KEYS[2], ARGV[1])
local daily = redis.call('INCR', KEYS[3])
if requests == 1 then redis.call('EXPIRE', KEYS[1], 120) end
if tokens == tonumber(ARGV[1]) then redis.call('EXPIRE', KEYS[2], 120) end
if daily == 1 then redis.call('EXPIRE', KEYS[3], 172800) end
if (tonumber(ARGV[2]) > 0 and requests > tonumber(ARGV[2])) or
   (tonumber(ARGV[3]) > 0 and tokens > tonumber(ARGV[3])) or
   (tonumber(ARGV[4]) > 0 and daily > tonumber(ARGV[4])) then
  redis.call('DECR', KEYS[1])
  redis.call('DECRBY', KEYS[2], ARGV[1])
  redis.call('DECR', KEYS[3])
  return 0
end
return 1
`)

func (b *RedisQuotaBackend) Allow(project string, estimatedTokens, rpm, tpm, rpd int) bool {
	now := time.Now().UTC()
	minute := now.Unix() / 60
	day := quotaDayKey(now)
	base := fmt.Sprintf("%s:%s", b.prefix, project)
	keys := []string{base + ":requests:" + strconv.FormatInt(minute, 10), base + ":tokens:" + strconv.FormatInt(minute, 10), base + ":daily:" + day}
	result, err := quotaScript.Run(context.Background(), b.client, keys, estimatedTokens, rpm, tpm, rpd).Int()
	return err == nil && result == 1
}

func (b *RedisQuotaBackend) Snapshot(project string, rpm, tpm, rpd int) map[string]any {
	now := time.Now().UTC()
	base := fmt.Sprintf("%s:%s", b.prefix, project)
	keys := []string{
		base + ":requests:" + strconv.FormatInt(now.Unix()/60, 10),
		base + ":tokens:" + strconv.FormatInt(now.Unix()/60, 10),
		base + ":daily:" + quotaDayKey(now),
	}
	values, err := b.client.MGet(context.Background(), keys...).Result()
	if err != nil {
		return map[string]any{"rpm": rpm, "tpm": tpm, "rpd": rpd, "state": "unavailable"}
	}
	count := func(index int) int64 {
		if index >= len(values) || values[index] == nil {
			return 0
		}
		parsed, _ := strconv.ParseInt(fmt.Sprint(values[index]), 10, 64)
		return parsed
	}
	return map[string]any{"rpm": rpm, "tpm": tpm, "rpd": rpd, "requests_last_minute": count(0), "estimated_tokens_last_minute": count(1), "requests_today": count(2), "quota_day_timezone": "America/Los_Angeles", "state": "observed"}
}
