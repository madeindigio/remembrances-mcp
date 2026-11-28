// Package principalmark lets the storage layer mark the principals it mints
// on the legacy path.
//
// principal.Principal carries an unexported provenance flag that only code of
// this module can set: pkg/principal installs the setter here at init, and an
// internal package cannot be imported from another module, so neither a
// token resolver nor a module outside this tree can mark a principal as
// local, whatever org it names.
package principalmark

// setLegacy is installed by pkg/principal. It takes any so that this package
// does not import pkg/principal and the two cannot form a cycle.
var setLegacy func(p any)

// Install is called by pkg/principal's init, and by nothing else.
func Install(set func(p any)) { setLegacy = set }

// MarkLegacy marks p (a *principal.Principal) as minted by the legacy path.
func MarkLegacy(p any) {
	if setLegacy != nil && p != nil {
		setLegacy(p)
	}
}
