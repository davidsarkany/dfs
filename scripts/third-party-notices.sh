#!/bin/sh
# Writes the licenses of everything that is compiled into the program, for THIRD_PARTY_NOTICES. Needs
# Go. There are no versions in it, so that it only changes if a license or a dependency does.
#
# Some source files contain code of others and have its license in a comment. Those come last.
set -eu
export LC_ALL=C CGO_ENABLED=0 GOOS=linux

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# For both architectures, because they do not have the same files.
list() { # <format>
  for arch in amd64 arm64; do
    GOARCH=$arch go list -deps -f "$1" ./cmd/dfs > "$work/$arch"
  done
  sort -u "$work/amd64" "$work/arm64" > "$work/sorted" # not a pipe, because that hides errors
  sed '/^$/d' "$work/sorted"
}

print() { # <title> <directory>
  printf '\n%s\n%s\n' "================================================================================" "$1"
  for file in "$2"/LICENSE* "$2"/COPYING* "$2"/NOTICE* "$2"/PATENTS*; do
    [ -f "$file" ] || continue
    printf '\n--- %s ---\n\n' "$(basename "$file")"
    tr -d '\r' < "$file"
  done
}

list '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' > "$work/modules"
# The files of others: "<package>/<name> <path>".
list '{{$p := .}}{{if not (and .Module .Module.Main)}}{{range .GoFiles}}{{$p.ImportPath}}/{{.}} {{$p.Dir}}/{{.}}
{{end}}{{range .SFiles}}{{$p.ImportPath}}/{{.}} {{$p.Dir}}/{{.}}
{{end}}{{end}}' > "$work/files"
[ -s "$work/modules" ]
[ -s "$work/files" ]

echo "DFS contains the following software of others, under these licenses."
print "The Go standard library (https://go.dev)" "$(go env GOROOT)"
while read -r path dir; do
  print "$path" "$dir"
done < "$work/modules"

printf '\n%s\n%s\n' "================================================================================" \
  "Notices in single source files of the above"
# Prints each comment with a copyright once, except those that only refer to a LICENSE file, which is
# above, or give up the copyright.
while read -r name path; do
  awk -v name="$name" '
    function finish() {
      if (tolower(text) ~ /copyright/ && text !~ /found [^\002]*LICENSE[^ \002]* file/ && text !~ /disclaims copyright/)
        printf "%s\001%s\n", name, text
      text = ""
    }
    function add(line) { sub(/[ \t]+$/, "", line); if (text != "" || line != "") text = text line "\002" }
    { sub(/\r$/, "") }
    in_block {
      line = $0
      if (line ~ /\*\//) { sub(/\*\/.*/, "", line); in_block = 0 }
      sub(/^[ \t]*\*+/, "", line)
      add(line)
      if (!in_block) finish()
      next
    }
    /^[ \t]*\/\// { line = $0; sub(/^[ \t]*\/\//, "", line); add(line); next }
    { finish() }
    /^[ \t]*\/\*/ && !/\*\// { line = $0; sub(/^[ \t]*\/\*[*-]*/, "", line); in_block = 1; add(line) }
    END { finish() }' "$path"
done < "$work/files" > "$work/notices"
awk -F '\001' '!seen[$2]++ {
  gsub(/\002/, "\n", $2)
  sub(/\n+$/, "\n", $2)
  printf "\n--- %s ---\n\n%s", $1, $2
}' "$work/notices"
