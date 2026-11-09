# Redis coordination contract

Production workers should use Redis Streams for durable task events, not Pub/Sub:

- `XADD kavachflow:events * event_type ...` appends an event.
- `XREADGROUP GROUP workers <consumer> ...` distributes work with at-least-once delivery.
- `XACK` acknowledges completed work.
- `XAUTOCLAIM` recovers abandoned work after a lease timeout.
- Stream retention must be bounded with `MAXLEN` or `MINID`.

The local MVP uses the in-process store and does not silently claim Redis is connected.
