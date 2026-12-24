package project

// liveWith builds the live slice document the check reads: the four named sets
// the slice's config actually carries.
func liveWith(functions []string, collections, buckets, databases []string) *LiveSlice {
	l := &LiveSlice{}
	for _, f := range functions {
		l.Config.Atomic.Functions = append(l.Config.Atomic.Functions,
			AtomicFunction{Name: f, MemoryBytes: 16 << 20})
	}
	if len(collections) > 0 {
		l.Config.Backbone.NoSQL.Collections = map[string]int{}
		for _, c := range collections {
			l.Config.Backbone.NoSQL.Collections[c] = 5 << 20
		}
	}
	if len(buckets) > 0 {
		l.Config.Backbone.Blobs.Buckets = map[string]int{}
		for _, b := range buckets {
			l.Config.Backbone.Blobs.Buckets[b] = 5 << 20
		}
	}
	if len(databases) > 0 {
		l.Config.Backbone.SQL.Databases = map[string]int{}
		for _, d := range databases {
			l.Config.Backbone.SQL.Databases[d] = 5 << 20
		}
	}
	return l
}

// manifestFrom builds a Manifest directly from a document, for tests that want a
// shape without writing a Driftfile to disk. There is no struct to populate —
// the document IS the manifest.
//
// A document built this way never passes through the key walker, so it has to be
// written in the spelling its READER reads.
func manifestFrom(slice Node) *Manifest {
	return &Manifest{doc: slice, slice: slice}
}
