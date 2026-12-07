# Regenerate from the repository root, with Redis already listening on localhost:6379:
#   vhs examples/videos/retry.tape
# The first attempt fails and the retry delay in the example is one second.
# Shrink with: gifsicle -O3 examples/videos/retry.gif -o examples/videos/retry.gif

Output examples/videos/retry.gif

Require go
Require redis-cli

Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 20
Set Width 900
Set Height 320
Set Padding 18
Set Framerate 8
Set TypingSpeed 20ms
Set WaitTimeout 90s

Hide
Type "export PS1='$ '"
Enter
Sleep 200ms
Type "go run ./examples/retry"
Enter
Wait+Screen@90s /retry-demo hello Linda/
Type "clear"
Enter
Sleep 300ms
Show

Type "go run ./examples/retry"
Enter
Wait+Screen@30s /retry-demo hello Linda/
Sleep 1s
