# Build web + Go for the Pi and deploy via the idempotent install.sh. Usage: .\deploy.ps1
$ErrorActionPreference = "Stop"
$pi = "dietpi@192.168.0.50"
Push-Location web; npm run build; Pop-Location
$env:GOOS = "linux"; $env:GOARCH = "arm64"; $env:CGO_ENABLED = "0"
$version = (git describe --tags --always --dirty)
go build -trimpath -ldflags "-s -w -X pibod/internal/api.Version=$version" -o bin/pibod ./cmd/pibod
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
ssh $pi "rm -rf /tmp/pibod-deploy && mkdir -p /tmp/pibod-deploy"
scp -q deploy/install.sh deploy/sudoers deploy/pibod.service deploy/pibod-helper bin/pibod "${pi}:/tmp/pibod-deploy/"
ssh $pi "sudo DATA=/mnt/data sh /tmp/pibod-deploy/install.sh /tmp/pibod-deploy/pibod > /tmp/pibod-deploy/install.log 2>&1 || { tail -20 /tmp/pibod-deploy/install.log; exit 1; }; sudo systemctl is-active pibod"
