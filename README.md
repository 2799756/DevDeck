# DevDeck

DevDeck is a small, native Windows workbench for starting and stopping local
development projects. It is implemented in Go using the Windows API directly
and has no third-party dependencies.

## Run

Build and run on Windows with Go 1.22 or newer:

```powershell
go build -ldflags="-H windowsgui" -o devdeck.exe ./cmd/devdeck
.\devdeck.exe
```

In the window, enter a project directory and a start command (for example,
`go run .` or `npm run dev`), then select **Add project**. Select a project and
use **Start** or **Stop** to manage its local process. DevDeck only runs a
project command after you explicitly select **Start**.

Projects are saved in `%AppData%\DevDeck\projects.json`. Closing DevDeck stops
processes it started. On non-Windows systems, building remains supported and
running the executable prints a platform notice.

## Development

```sh
go test ./...
GOOS=windows GOARCH=amd64 go build ./cmd/devdeck
```