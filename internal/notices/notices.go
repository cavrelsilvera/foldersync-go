// Package notices carries the licences of the software FolderSync includes.
package notices

import _ "embed"

// Text is THIRD_PARTY_NOTICES.txt, which the build also copies next to the exe.
//
//go:embed THIRD_PARTY_NOTICES.txt
var Text string
