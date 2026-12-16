package api

import (
	"fmt"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"strings"
)

// buildClientAccessProfiles renders the effective profile of every listening
// endpoint. Only profile-scoped labels provide a display override: node-wide
// client display values are deliberately not inherited, so an upgraded node
// never has to clear the same legacy value on every port. The node-wide
// client address still participates as an automatic candidate.
func buildClientAccessProfiles(engine core.Engine, inputs []serverconfig.Input, candidates []serverconfig.ClientAddressCandidate, serverName string, labels map[string]string) []clientAccessProfile {
	profiles := make([]clientAccessProfile, 0, len(inputs))
	for _, input := range inputs {
		profile, err := buildClientAccessProfile(engine, input, candidates, serverName, labels)
		if err != nil {
			profile.Error = err.Error()
		}
		profiles = append(profiles, profile)
	}
	return profiles
}

func buildClientAccessProfile(engine core.Engine, input serverconfig.Input, candidates []serverconfig.ClientAddressCandidate, serverName string, labels map[string]string) (clientAccessProfile, error) {
	address, mode, overridden := serverconfig.ClientDialAddress(engine, input, candidates, labels)
	if overridden {
		input.ClientAddress = ""
	}
	name, nameOverridden := "", false
	if value, exists := labels[core.ClientProfileNameLabel(engine, input.Listen, input.Port)]; exists {
		name, nameOverridden = value, true
	}
	profile, err := serverconfig.BuildClientProfileNamed(input, address, serverName, name)
	protocol, found := serverconfig.FindProtocol(engine, input.Protocol)
	if !found {
		protocol.Name = input.Protocol
		if err == nil {
			err = fmt.Errorf("不支持此入站协议")
		}
	}
	return clientAccessProfile{
		Tag: input.Tag, Protocol: protocol.Name, Port: input.Port, Profile: profile,
		ClientName: name, NameOverridden: nameOverridden,
		Address: address, AddressMode: mode, AddressOverridden: overridden,
	}, err
}

func buildClientAccessAddressOptions(engine core.Engine, inputs []serverconfig.Input, candidates []serverconfig.ClientAddressCandidate, serverName string, labelSets ...map[string]string) []clientAccessAddressOption {
	// A per-profile manual hostname may differ from every host-wide address.
	// Publish it only for that profile; do not use it as another port's
	// automatic candidate or discard the entire entry when all ports override.
	candidates = append([]serverconfig.ClientAddressCandidate(nil), candidates...)
	for _, input := range inputs {
		domain := serverconfig.ManagedTLSClientDomain(input)
		found := domain == ""
		for _, candidate := range candidates {
			found = found || candidate.Address == domain
		}
		if !found {
			candidates = append(candidates, serverconfig.ClientAddressCandidate{Address: domain,
				Source: "入站证书域名", Family: "hostname", TLSDomainOnly: true})
		}
	}
	labels := map[string]string{}
	if len(labelSets) > 0 {
		labels = labelSets[0]
	}
	for _, input := range inputs {
		address := clientInputAddress(engine, input, labels)
		found := address == ""
		for _, candidate := range candidates {
			found = found || candidate.Address == address
		}
		if !found {
			candidates = append(candidates, serverconfig.ClientAddressCandidate{Address: address, Source: "入站手动设置", Family: serverconfig.ClientAddressFamily(address), ProfileOnly: true})
		}
	}

	options := make([]clientAccessAddressOption, 0, len(candidates))
	for _, candidate := range candidates {
		profiles := make([]clientAccessProfile, 0, len(inputs))
		for _, input := range inputs {
			manual := clientInputAddress(engine, input, labels)
			if candidate.TLSDomainOnly && serverconfig.ManagedTLSClientDomain(input) != candidate.Address && manual != candidate.Address {
				continue
			}
			if manual != "" && manual != candidate.Address || candidate.ProfileOnly && manual == "" {
				continue
			}
			// The profile-specific address is the most local override; resolve it
			// before exporting so displayed address and native client agree.
			input.ClientAddress = ""

			name, overridden := "", false
			if len(labelSets) > 0 {
				if value, exists := labelSets[0][core.ClientProfileNameLabel(engine, input.Listen, input.Port)]; exists {
					name, overridden = value, true
				}
			}
			profile, err := serverconfig.BuildClientProfileNamed(input, candidate.Address, serverName, name)
			if err != nil {
				continue
			}
			protocol, found := serverconfig.FindProtocol(engine, input.Protocol)
			if !found {
				continue
			}
			profiles = append(profiles, clientAccessProfile{Tag: input.Tag, Protocol: protocol.Name, Port: input.Port, Profile: profile, ClientName: name, NameOverridden: overridden})
		}
		if len(profiles) > 0 {
			options = append(options, clientAccessAddressOption{
				Address: candidate.Address, Source: candidate.Source, Family: candidate.Family, Profiles: profiles,
			})
		}
	}
	return options
}

func clientInputAddress(engine core.Engine, input serverconfig.Input, labels map[string]string) string {
	address := input.ClientAddress
	if override := strings.TrimSpace(labels[core.ClientProfileAddressLabel(engine, input.Listen, input.Port)]); override != "" {
		address = override
	}
	if normalized, err := serverconfig.NormalizeClientAddress(address); err == nil {
		return normalized
	}
	return address
}

func firstLabel(agent core.Agent, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(agent.Labels[key]); value != "" {
			return value
		}
	}
	return ""
}
