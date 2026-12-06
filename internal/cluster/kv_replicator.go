package cluster

import "bytes"

var ReplicatedPrefixes = [][]byte{
	[]byte("s3key:"),
	[]byte("iamuser:"),
	[]byte("iamgroup:"),
	[]byte("iampolicy:"),
	[]byte("iamrole:"),
	[]byte("iamsession:"),
	[]byte("bucket:"),
	[]byte("encryption:"),
	[]byte("objectlock:"),
	[]byte("ssekr:"),
	[]byte("ssekms:"),
	[]byte("lifecycle:"),
	[]byte("cors:"),
	[]byte("tagging:"),
	[]byte("website:"),
	[]byte("logging:"),
	[]byte("cluster:layout:"),
	[]byte("mpu:"),
	[]byte("mpupart:"),
	[]byte("version:"),
	[]byte("kmsrewrap:"),
	[]byte("usagecontrib:"),
	[]byte("clustermigration:"),
}

// purgeablePrefixes hold per-object records, written by the thousand. Their tombstones go once
// every member holds them and no log still carries a write they delete, where the tombstone of a
// setting stays forever.
var purgeablePrefixes = [][]byte{
	[]byte("mpu:"),
	[]byte("mpupart:"),
	[]byte("version:"),
}

func purgeablePrefixIndex(key []byte) int {
	for i, p := range purgeablePrefixes {
		if bytes.HasPrefix(key, p) {
			return i
		}
	}
	return -1
}

func isReplicated(key []byte) bool {
	for _, p := range ReplicatedPrefixes {
		if bytes.HasPrefix(key, p) {
			return true
		}
	}
	return false
}
