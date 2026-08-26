package libbench

// HashEmbedder is the offline stand-in embedder: a text's term frequencies,
// feature-hashed into a fixed number of buckets.
//
// # What it is for
//
// A trial whose subject is the PATH — the index, the fusion, the reading rule, the
// provenance object — needs an index, and an index needs vectors. It does not need
// vectors that mean anything. This produces vectors deterministically, offline, with no
// endpoint and no credential, and cosine over them tracks TOKEN OVERLAP.
//
// # What it is not
//
// It is not a model and it must not be read as one. Token overlap is not meaning: two
// documents saying the same thing in different words are far apart here and near each
// other under a real embedder, and that difference is exactly the thing an embedding
// model is bought for. So a gate resting on semantic nearness is a gate about the
// embedder and belongs on the ladder (TestSearch_SemanticMatch_Integration is that
// gate); a gate resting on the path is one this can serve, provided it measures the
// property of its corpus that it depends on rather than assuming it.
//
// # Why it is here rather than in a test file
//
// It was written three times — once beside the reranker's arithmetic gate, once beside
// the spread pin, and once more would have made three — each time with the same comment
// saying the previous one could not be imported because it lived in a test file. This
// one does not, so the next caller has one to use.

import (
	"context"
	"hash/fnv"
	"strings"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// HashEmbedderDims is the bucket count a caller gets by asking for none. 256 is what
// both existing copies use.
const HashEmbedderDims = 256

// HashEmbedderModel is the model IDENTITY an index built with this carries. It is a
// name and not a claim: the store records the embedding model beside the vectors so a
// changed model discards them, and a stand-in's index must not be mistakable for one a
// real model produced.
const HashEmbedderModel = "libbench-hash-256"

type HashEmbedder struct {
	// Dims is the bucket count. Zero means HashEmbedderDims.
	Dims int
}

func (e HashEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	dims := e.Dims
	if dims <= 0 {
		dims = HashEmbedderDims
	}
	v := make([]float64, dims)
	any := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
		if len(w) < 3 {
			continue
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%uint32(dims)]++
		any = true
	}
	if !any {
		// The constructor refuses an all-zero vector; an empty text is "at the origin
		// bucket".
		v[0] = 1
	}
	return vector.New(v)
}
