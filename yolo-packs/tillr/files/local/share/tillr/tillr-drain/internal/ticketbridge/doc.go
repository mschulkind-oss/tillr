// tillr-arch: layer=0 imports=

// Package ticketbridge supervises tillr-bridge when [[tickets.bridge]] is configured
// and atomically enqueues external_ticket_outbox lifecycle updates on item transitions
// (D-ETB5).
package ticketbridge
