package heavyproof

// RedCapHeldKind names the stored drain.red-cap event. Nothing writes it any more; the
// constant stays so the planner still decodes events saved before the red cap was removed.
// The final cleanup part retires it with the planner reader.
const RedCapHeldKind = "drain.red-cap"
