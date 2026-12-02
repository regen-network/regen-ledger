package recoverylock

import _ "embed"

//go:embed listed.txt
var listedFile []byte

//go:embed params.json
var paramsFile []byte
