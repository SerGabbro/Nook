// Package server wires everything together: it owns the route tables of the
// private and public listeners, applies the middleware chain and runs the
// two HTTP servers until shutdown.
package server
