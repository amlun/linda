# Examples

![A delayed Redis job](videos/delayed.gif)

![A PostgreSQL job](videos/postgres.gif)

Run these from a repository checkout. Redis examples expect Redis at
`localhost:6379` unless `LINDA_REDIS_URL` is set. The PostgreSQL and mixed
examples read `LINDA_POSTGRES_URL` and do not create tables unless `-migrate`
is passed. `postgres` uses one shared store. `mixed` keeps the Redis broker
and the PostgreSQL saver independent.

| Program | What it does |
| --- | --- |
| [`redis`](redis/main.go) | Publishes one job, prints `hello Linda`, and exits. |
| [`delayed`](delayed/main.go) | Publishes a job with a two-second delay, then prints it. |
| [`retry`](retry/main.go) | Fails the first attempt and succeeds one second later. `RetryDelay` overrides the 300 second default. |
| [`postgres`](postgres/main.go) | One `NewPostgres` store, so enqueue and completion commit the saved job and the queue ID together. [`example/postgres`](../example/postgres/main.go) is the same transactional flow. |
| [`mixed`](mixed/main.go) | Redis broker and PostgreSQL saver from separate `NewBroker` and `NewSaver` calls. The save and the publish do not share a transaction. |

`example/postgres`, `example/print_args`, and `example/push_jobs` remain
supported. The programs under `examples/` use `Enqueue` and exit on their own.

Handlers in these programs are safe to run more than once. The retry program
keeps an in-memory idempotency key so a redelivery of the successful attempt
does not print the payload again. A real service should store that key outside
the process.

## Demo recordings

[`videos/`](videos) contains Charm VHS tapes and the GIFs embedded in the
README. Redis must already be running. From the repository root:

```sh
vhs examples/videos/quickstart.tape
vhs examples/videos/delayed.tape
vhs examples/videos/retry.tape
vhs examples/videos/postgres.tape
gifsicle -O3 examples/videos/quickstart.gif -o examples/videos/quickstart.gif
gifsicle -O3 examples/videos/delayed.gif -o examples/videos/delayed.gif
gifsicle -O3 examples/videos/retry.gif -o examples/videos/retry.gif
gifsicle -O3 examples/videos/postgres.gif -o examples/videos/postgres.gif
```

Export `LINDA_POSTGRES_URL` before the PostgreSQL tape. The tape does not
store the URL. Use the placeholder from the main README and a database you
can migrate.

The tapes hide one warm-up run so compilation does not dominate the GIF, then
show `go run` for real. VHS 0.10 writes the GIF next to the paths in each tape.
