// Package csharproslyn carries the Roslyn helper's source, so that codemap can
// build it on the machine that has dotnet.
package csharproslyn

import "embed"

//go:embed Program.cs
var Source embed.FS
