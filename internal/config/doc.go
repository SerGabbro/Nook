// Package config turns environment variables and command-line flags into a
// validated Config. Every setting has a NOOK_* variable and a matching flag;
// the flag wins. Nothing else in the server reads the environment.
package config
