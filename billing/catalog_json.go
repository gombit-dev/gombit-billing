package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

const (
	// MaxCatalogBytes is the largest document that ParseCatalog reads.
	MaxCatalogBytes = 1 << 20

	maxCatalogDepth = 8
)

// Every field name and limit key in a catalog matches this. encoding/json ignores
// case when it matches field names, so other spellings have to be refused here.
var catalogNamePattern = regexp.MustCompile(`^[a-z0-9_-]+$`)

// ParseCatalog reads a JSON catalog and validates it. Unlike encoding/json it
// refuses unknown, repeated, differently cased and null fields, and anything after
// the document. Invalid UTF-8 is refused by the rules for keys and labels, because
// decoding turns it into U+FFFD.
func ParseCatalog(document []byte) (*Catalog, error) {
	var found problems
	if len(document) > MaxCatalogBytes {
		found.add(CodeInvalidJSON, "", fmt.Sprintf("must be at most %d bytes", MaxCatalogBytes))
		return nil, found.err(ErrInvalidCatalog)
	}

	tokens := json.NewDecoder(bytes.NewReader(document))
	tokens.UseNumber()
	err := checkValue(tokens, &found, "", 0)
	if err == nil {
		if _, next := tokens.Token(); !errors.Is(next, io.EOF) {
			err = errors.New("unexpected data after the catalog")
		}
	}
	var spec CatalogSpec
	if err == nil && len(found) == 0 {
		decoder := json.NewDecoder(bytes.NewReader(document))
		decoder.DisallowUnknownFields()
		err = decoder.Decode(&spec)
	}
	if err != nil {
		found.add(CodeInvalidJSON, "", err.Error())
	}
	if err := found.err(ErrInvalidCatalog); err != nil {
		return nil, err
	}
	return NewCatalog(spec)
}

// checkValue reads one value and reports what encoding/json would let through.
func checkValue(tokens *json.Decoder, found *problems, path string, depth int) error {
	if depth > maxCatalogDepth {
		return errors.New("nested too deeply")
	}
	token, err := tokens.Token()
	if err != nil {
		return err
	}
	switch token {
	case nil:
		found.add(CodeInvalidJSON, path, "must not be null")
	case json.Delim('['):
		for i := 0; tokens.More(); i++ {
			if err := checkValue(tokens, found, fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
				return err
			}
		}
		_, err = tokens.Token()
	case json.Delim('{'):
		seen := map[string]bool{}
		for tokens.More() {
			token, err := tokens.Token()
			if err != nil {
				return err
			}
			name, _ := token.(string) // object names are always strings
			at := name
			if path != "" {
				at = path + "." + name
			}
			if !catalogNamePattern.MatchString(name) {
				found.add(CodeInvalidJSON, at, "names use lowercase letters, digits, hyphens and underscores")
			}
			if seen[name] {
				found.add(CodeInvalidJSON, at, "appears twice")
			}
			seen[name] = true
			if err := checkValue(tokens, found, at, depth+1); err != nil {
				return err
			}
		}
		_, err = tokens.Token()
	}
	return err
}
