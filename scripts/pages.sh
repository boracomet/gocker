#!/bin/sh
# Looks for names that do not exist in the pages of the panel. They have no build step, so nothing else would notice a
# button that does nothing. Uses the checker of TypeScript, of any version (TSC=... for one that is there already).
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cat > "$work/tsconfig.json" <<JSON
{"compilerOptions": {"allowJs": true, "checkJs": true, "noEmit": true, "strict": false, "noImplicitAny": false,
  "target": "esnext", "module": "esnext", "moduleResolution": "bundler", "lib": ["esnext", "dom", "dom.iterable"], "types": []},
 "include": ["$root/web/static/assets/js/**/*.js", "$work/loaded.d.ts"]}
JSON
echo 'declare const Terminal: any, FitAddon: any; // the terminal loads them with a script tag' > "$work/loaded.d.ts"
# 2304, 2552, 18004: a name nobody defined. 2305, 2307, 2614, 2724: an import that is not there. 2448, 2451, 2588: used
# too early, defined twice, a constant that is changed. 1xxx: not JavaScript at all. The other hints are about types.
${TSC:-npx --yes --package typescript@5.9.3 tsc} -p "$work" > "$work/all" || grep -q 'error TS' "$work/all" || { cat "$work/all"; echo "The checker did not run." >&2; exit 1; }
if grep -E 'error TS(2304|2552|18004|2305|2307|2614|2724|2448|2451|2588|1[0-9]{3}):' "$work/all"; then exit 1; fi
echo "Every name in the pages exists."
