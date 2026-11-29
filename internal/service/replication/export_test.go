package replication

func SetMultipartLimitsForTest(threshold, part int64) func() {
	prevThreshold, prevPart := multipartThreshold, minPartSize
	multipartThreshold, minPartSize = threshold, part
	return func() { multipartThreshold, minPartSize = prevThreshold, prevPart }
}

func SetResyncBatchForTest(versions int) func() {
	prev := resyncBatchVersions
	resyncBatchVersions = versions
	return func() { resyncBatchVersions = prev }
}
