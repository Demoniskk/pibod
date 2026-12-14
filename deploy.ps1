# Build web + Go for the Pi and deploy. Usage: .\deploy.ps1
$ErrorActionPreference = "Stop"
Push-Location web; npm run build; Pop-Location
$env:GOOS = "linux"; $env:GOARCH = "arm64"; $env:CGO_ENABLED = "0"
$version = (git describe --tags --always --dirty)
go build -trimpath -ldflags "-s -w -X pibod/internal/api.Version=$version" -o bin/pibod ./cmd/pibod
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
scp bin/pibod dietpi@192.168.0.50:/tmp/pibod
ssh dietpi@192.168.0.50 "sudo install -m 0755 /tmp/pibod /usr/local/bin/pibod && sudo systemctl restart pibod && sudo systemctl is-active pibod"
