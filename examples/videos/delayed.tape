# Regenerate from the repository root, with Redis already listening on localhost:6379:
#   vhs examples/videos/delayed.tape
# The job is published with a two-second delay.
# Shrink with: gifsicle -O3 examples/videos/delayed.gif -o examples/videos/delayed.gif

Output examples/videos/delayed.gif

Require go
Require redis-cli

Set Shell bash
Set FontFamily "DejaVu Sans Mono"
Set FontSize 20
Set Width 920
Set Height 320
Set Padding 18
Set Framerate 8
Set TypingSpeed 20ms
Set WaitTimeout 90s

Hide
Type "export PS1='$ '"
Enter
Sleep 200ms
Type "go run ./examples/delayed"
Enter
Wait+Screen@90s /hello after 2s/
Type "clear"
Enter
Sleep 300ms
Show

Type "go run ./examples/delayed"
Enter
Wait+Screen@20s /hello after 2s/
Sleep 1s
