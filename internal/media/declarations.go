package media

// TrackDecl is the explicit, highest-precedence track declaration. In
// production it arrives with the production manifest/EDL; in the demo it is
// emitted by the fixture generator next to each container. Fields left zero
// mean "not declared at track level", in which case container declarations
// and inferred values remain eligible.
type TrackDecl struct {
	HasRotation bool  `json:"has_rotation,omitempty"`
	Rotation    int   `json:"rotation,omitempty"`
	HasCrop     bool  `json:"has_crop,omitempty"`
	Crop        Crop  `json:"crop,omitempty"`
	HasColor    bool           `json:"has_color,omitempty"`
	Color       ColorDesc      `json:"color,omitempty"`
}

// TrackDeclSet maps stream index to its explicit declaration.
type TrackDeclSet map[int]TrackDecl
