git rule: never add a "Co-Authored-By" note to any git commit.

Never use a directory named testdata to store helper files for test. Instead
use a directory named test_vectors. The Go fuzzer can store ephermeral data
in a testdata/ directory and we don't want file loss or collisions.

