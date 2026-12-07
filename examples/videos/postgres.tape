# Regenerate from the repository root. Export LINDA_POSTGRES_URL first; the
# URL is not stored in this tape and is not typed on screen. PostgreSQL must
# already be listening and the schema must be one this role can migrate.
#   LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable' \
#     vhs examples/videos/postgres.tape
# Shrink with: gifsicle -O3 examples/videos/postgres.gif -o examples/videos/postgres.gif

Output examples/videos/postgres.gif

Require go

Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 20
Set Width 980
Set Height 260
Set Padding 18
Set Framerate 8
Set TypingSpeed 18ms
Set WaitTimeout 90s

Hide
Type "export PS1='$ '"
Enter
Sleep 200ms
Type "go run ./examples/postgres -migrate"
Enter
Wait+Screen@90s /hello PostgreSQL/
Type "clear"
Enter
Sleep 300ms
Show

Type "go run ./examples/postgres -migrate"
Enter
Wait+Screen@30s /hello PostgreSQL/
Sleep 1s
