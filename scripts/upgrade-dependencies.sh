#!/usr/bin/env bash
# Upgrades every module of the build list to its newest release whose go.mod the running Go can build: go get -u
# stops at the first release that needs a newer Go.
set -euo pipefail

have=$(go env GOVERSION | sed 's/^go//')
# go list -m refuses a release that needs a newer Go: its go.mod is read from the proxy.
proxy=$(go env GOPROXY | tr ',|' '\n\n' | grep -m1 '^https://' || echo https://proxy.golang.org)

# True when version $1 is newer than $2.
newer() {
  [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]
}

# -mod=mod: listing all reads go.mod files whose sums a tidy go.sum leaves out.
modules=$(go list -mod=mod -m -f '{{if not .Main}}{{.Path}} {{.Version}}{{end}}' all)
targets=()
while read -r mod current; do
  [ -n "$mod" ] || continue
  escaped=$(printf '%s' "$mod" | perl -pe 's/([A-Z])/!\l$1/g')
  releases=$(go list -m -versions -f '{{range .Versions}}{{.}}{{"\n"}}{{end}}' "$mod")
  for ver in $(printf '%s\n' "$releases" | { grep -v -- '-' || true; } | sort -rV); do
    # Never below the version the build list already holds.
    newer "${ver#v}" "${current#v}" || break
    need=$(curl -fsS --retry 3 --retry-all-errors --max-time 30 "$proxy/$escaped/@v/$ver.mod" | awk '$1 == "go" && !found {print $2; found = 1}')
    if [ -z "$need" ] || ! newer "$need" "$have"; then
      targets+=("$mod@$ver")
      break
    fi
  done
done <<< "$modules"

if [ ${#targets[@]} -gt 0 ]; then
  go get "${targets[@]}"
fi
go mod tidy
