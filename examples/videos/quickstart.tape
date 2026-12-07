# Regenerate from the repository root, with Redis already listening on localhost:6379:
#   vhs examples/videos/quickstart.tape
# Then shrink the GIF: gifsicle -O3 examples/videos/quickstart.gif -o examples/videos/quickstart.gif

Output examples/videos/quickstart.gif

Require go
Require redis-cli

Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 20
Set Width 860
Set Height 260
Set Padding 18
Set Framerate 8
Set TypingSpeed 20ms
Set WaitTimeout 90s

Hide
Type "export PS1='$ '"
Enter
Sleep 200ms
Type "go run ./examples/redis"
Enter
Wait+Screen@90s /hello Linda/
Type "clear"
Enter
Sleep 300ms
Show

Type "go run ./examples/redis"
Enter
Wait+Screen@30s /hello Linda/
Sleep 1s
