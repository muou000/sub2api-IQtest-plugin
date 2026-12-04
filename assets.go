package main

import "embed"

//go:embed web/index.html web/app.js web/style.css
var webFiles embed.FS
