#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p docs/demo
cp web/index.html web/app.css web/app.js web/model.js web/mark.svg docs/demo/
touch docs/.nojekyll
