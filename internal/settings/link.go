package settings

import "encoding/json"

// LinkRules tells which rules link a run to an item: `linking` of the settings doc.
type LinkRules struct {
	Card    bool `json:"card"`
	Folder  bool `json:"folder"`
	Head    bool `json:"head"`
	Branch  bool `json:"branch"`
	Prefix  bool `json:"prefix"`
	PR      bool `json:"pr"`
	Trailer bool `json:"trailer"`
}

// UnmarshalJSON keeps a rule on when the doc does not name it.
func (r *LinkRules) UnmarshalJSON(b []byte) error {
	type rules LinkRules
	all := rules{true, true, true, true, true, true, true}
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	*r = LinkRules(all)
	return nil
}
