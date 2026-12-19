#!/bin/sh
# Assemble the landing page into site/dist from site/ and docs/ (the demo
# animation and the screenshots stay single-sourced in docs/).
# Usage: sh site/build.sh
set -eu
cd "$(dirname "$0")/.."
rm -rf site/dist
mkdir -p site/dist/assets site/dist/fonts site/dist/docs
cp site/index.html site/styles.css site/copy.js site/favicon.svg \
   site/robots.txt site/sitemap.xml site/llms.txt site/dist/
cp site/fonts/* site/dist/fonts/
cp site/docs/index.html site/dist/docs/index.html
cp docs/demo.svg site/dist/assets/demo.svg
cp docs/social-preview.png site/dist/assets/og-image.png
# Screenshots as lossless WebP (about 5x smaller than the PNGs, pixel-identical).
command -v cwebp >/dev/null || { echo "cwebp is required (brew install webp)" >&2; exit 1; }
for n in pi opencode; do
  cwebp -quiet -lossless -z 9 "docs/screenshots/$n.png" -o "site/dist/assets/$n.webp"
done
if grep -n '—' site/dist/index.html site/dist/docs/index.html; then echo "em dash in a page" >&2; exit 1; fi
if grep -n 'PI_W\|OC_W\|PLACEHOLDER' site/dist/index.html; then echo "placeholder left in index.html" >&2; exit 1; fi
( cd site/dist && find . -type f | sort )
