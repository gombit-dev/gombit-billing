// Package billing is the domain of Gombit Billing: the catalog of plans and
// offers, the policy that turns a provider's subscription state into access, and
// the port a payment provider implements.
//
// It imports the standard library only. If a state is uncertain the package denies
// paid access and says why, and the zero value of its types never grants anything.
//
// The package answers what a subject's plan allows. Whether an actor may manage
// that subject's billing, or act on a given record, is for the application to check.
package billing
