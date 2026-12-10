//go:build race

package commands

// Under -race the full seeded corpus took ~393s in an isolated run, which
// endangers the package budget in a full race lane. This is a prefix of the
// same fixed-seed sequences (rand is seeded per template and consumed in
// order), so every case here also runs in the normal corpus.
const propertyCases = 200
