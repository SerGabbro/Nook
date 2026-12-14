package httpx

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"
)

// TooMany answers 429 "too_many_attempts". When the wait is known it also
// says when to come back, in Retry-After and in the message.
func TooMany(w http.ResponseWriter, wait time.Duration) {
	msg := "Too many attempts. Please wait a while and try again."
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		msg = fmt.Sprintf("Too many attempts. Try again in %s.", humanWait(wait))
	}
	Error(w, http.StatusTooManyRequests, "too_many_attempts", msg)
}

func humanWait(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(math.Ceil(d.Seconds())))
	}
	if m := int(math.Ceil(d.Minutes())); m > 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "1 minute"
}
