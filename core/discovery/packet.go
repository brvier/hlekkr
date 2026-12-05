// Package discovery finds devices on the local network with multicast DNS
// (DNS-SD service brand.MDNSService, RFC 6762/6763) and lists the addresses
// a device can advertise. An answer only tells where a device claims to be:
// the transport still checks its identity before anything is exchanged.
package discovery

import (
	"errors"
	"strings"

	"golang.org/x/net/dns/dnsmessage"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
)

const (
	ttl       = 120 // seconds, RFC 6762 recommendation for SRV/TXT
	maxPacket = 9000
)

var serviceName = dnsmessage.MustNewName(brand.MDNSService + ".local.")

func idLabel(id identity.DeviceID) string { return strings.ReplaceAll(id.String(), "-", "") }

func instanceName(id identity.DeviceID) (dnsmessage.Name, error) {
	return dnsmessage.NewName(idLabel(id) + "." + serviceName.String())
}

func hostName(id identity.DeviceID) (dnsmessage.Name, error) {
	return dnsmessage.NewName(idLabel(id) + ".local.")
}

// buildQuery asks for every instance of the service.
func buildQuery() ([]byte, error) {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{Name: serviceName, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}); err != nil {
		return nil, err
	}
	return b.Finish()
}

// buildResponse announces this device: PTR, SRV and TXT records, plus the
// addresses of the interface the packet leaves from. pairWith, if not zero,
// is the device whose pairing payload this one is using (TXT "pair=").
func buildResponse(self identity.DeviceID, port int, ips [][]byte, pairWith identity.DeviceID) ([]byte, error) {
	inst, err := instanceName(self)
	if err != nil {
		return nil, err
	}
	host, err := hostName(self)
	if err != nil {
		return nil, err
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	b.EnableCompression()
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	hdr := func(name dnsmessage.Name, flush bool) dnsmessage.ResourceHeader {
		class := dnsmessage.ClassINET
		if flush {
			class |= 1 << 15 // cache-flush bit: unique records (RFC 6762 §10.2)
		}
		return dnsmessage.ResourceHeader{Name: name, Class: class, TTL: ttl}
	}
	if err := b.PTRResource(hdr(serviceName, false), dnsmessage.PTRResource{PTR: inst}); err != nil {
		return nil, err
	}
	if err := b.SRVResource(hdr(inst, true), dnsmessage.SRVResource{Port: uint16(port), Target: host}); err != nil {
		return nil, err
	}
	txt := []string{"id=" + idLabel(self), "v=1"}
	if pairWith != (identity.DeviceID{}) {
		txt = append(txt, "pair="+idLabel(pairWith))
	}
	if err := b.TXTResource(hdr(inst, true), dnsmessage.TXTResource{TXT: txt}); err != nil {
		return nil, err
	}
	if err := b.StartAdditionals(); err != nil {
		return nil, err
	}
	for _, ip := range ips {
		switch len(ip) {
		case 4:
			err = b.AResource(hdr(host, true), dnsmessage.AResource{A: [4]byte(ip)})
		case 16:
			err = b.AAAAResource(hdr(host, true), dnsmessage.AAAAResource{AAAA: [16]byte(ip)})
		}
		if err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

// announcement is one device found in a response.
type announcement struct {
	ID   identity.DeviceID
	Port int
	// PairWith: the device whose pairing payload it is using, if any.
	PairWith identity.DeviceID
}

// parsed is what a packet means for this service.
type parsed struct {
	// Query: the packet asks for the service; answer it.
	Query bool
	Found []announcement
}

var errNotOurs = errors.New("not a packet for this service")

// parsePacket reads a packet from the network. It never fails on unrelated
// records: anything that is not about the service is skipped.
func parsePacket(b []byte) (parsed, error) {
	var out parsed
	var p dnsmessage.Parser
	h, err := p.Start(b)
	if err != nil {
		return out, err
	}
	if !h.Response {
		qs, err := p.AllQuestions()
		if err != nil {
			return out, err
		}
		for _, q := range qs {
			if strings.EqualFold(q.Name.String(), serviceName.String()) && (q.Type == dnsmessage.TypePTR || q.Type == dnsmessage.TypeALL) {
				out.Query = true
			}
		}
		return out, nil
	}
	if err := p.SkipAllQuestions(); err != nil {
		return out, err
	}
	// Collect SRV ports and TXT identifiers per instance name, from answers
	// and additional records alike.
	ports := map[string]int{}
	ids := map[string]identity.DeviceID{}
	pairs := map[string]identity.DeviceID{}
	collect := func(next func() (dnsmessage.ResourceHeader, error), skip func() error,
		srv func() (dnsmessage.SRVResource, error), txt func() (dnsmessage.TXTResource, error)) error {
		for {
			rh, err := next()
			if errors.Is(err, dnsmessage.ErrSectionDone) {
				return nil
			}
			if err != nil {
				return err
			}
			name := strings.ToLower(rh.Name.String())
			if !strings.HasSuffix(name, "."+strings.ToLower(serviceName.String())) {
				if err := skip(); err != nil {
					return err
				}
				continue
			}
			switch rh.Type {
			case dnsmessage.TypeSRV:
				r, err := srv()
				if err != nil {
					return err
				}
				ports[name] = int(r.Port)
			case dnsmessage.TypeTXT:
				r, err := txt()
				if err != nil {
					return err
				}
				for _, kv := range r.TXT {
					if v, ok := strings.CutPrefix(kv, "id="); ok {
						if id, err := identity.ParseDeviceID(v); err == nil {
							ids[name] = id
						}
					}
					if v, ok := strings.CutPrefix(kv, "pair="); ok {
						if id, err := identity.ParseDeviceID(v); err == nil {
							pairs[name] = id
						}
					}
				}
			default:
				if err := skip(); err != nil {
					return err
				}
			}
		}
	}
	if err := collect(p.AnswerHeader, p.SkipAnswer, p.SRVResource, p.TXTResource); err != nil {
		return out, err
	}
	if err := p.SkipAllAuthorities(); err != nil {
		return out, err
	}
	if err := collect(p.AdditionalHeader, p.SkipAdditional, p.SRVResource, p.TXTResource); err != nil {
		return out, err
	}
	for name, id := range ids {
		// The instance label must be the announced ID: a TXT record cannot
		// redirect another device's name.
		if !strings.HasPrefix(name, strings.ToLower(idLabel(id))+".") {
			continue
		}
		if port, ok := ports[name]; ok && port > 0 {
			out.Found = append(out.Found, announcement{ID: id, Port: port, PairWith: pairs[name]})
		}
	}
	if !out.Query && len(out.Found) == 0 {
		return out, errNotOurs
	}
	return out, nil
}
