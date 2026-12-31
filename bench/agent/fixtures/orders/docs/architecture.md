# Architecture

Requests flow one way: `api` -> `service` -> `store`.

- `store` holds the data.
- `service` holds the business logic, and is the only package that uses `store`.
- `api` turns HTTP into calls on `service`. It must not import `store`: what it needs from the data layer, `service` provides.
- `payments` talks to the card processor.
- `clock` is the only package that sleeps or starts timers. Everything else must not call `time.Sleep`, `time.After`, `time.Tick`, `time.NewTimer`, `time.NewTicker` or `time.AfterFunc`; it waits through a `clock.Clock`, so tests can control time and a wait ends when its context does.
