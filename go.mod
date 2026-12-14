module devdeck

go 1.27.5

require (
	github.com/jchv/go-webview2 v0.0.0-20260205173254-56598839c808
	github.com/lxn/win v0.0.0-20210218163916-a377121e959e
	golang.org/x/sys v0.51.0
)

replace github.com/jchv/go-webview2 => ./third_party/go-webview2
