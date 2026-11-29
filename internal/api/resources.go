package api

import (
	"net/http"

	"github.com/qimaoww/qcontrolhub/internal/configschema"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"golang.org/x/sync/errgroup"
)

type configCatalogResource struct {
	Catalog   configschema.Catalog    `json:"catalog"`
	Protocols []serverconfig.Protocol `json:"protocols"`
}

type configInboundTargetResource struct {
	Tag  string `json:"tag"`
	Port int    `json:"port"`
	Kind string `json:"kind"`
}

type configInboundRowResource struct {
	serverconfig.NativeInbound
	ProjectionIndex *int `json:"projection_index,omitempty"`
	PresetEditable  bool `json:"preset_editable,omitempty"`
	ClientExport    bool `json:"client_export,omitempty"`
}

type agentConfigWorkspaceResource struct {
	SourceContent     string                           `json:"source_content,omitempty"`
	OutboundBindings  map[string]string                `json:"outbound_bindings"`
	OutboundFallbacks map[string][]string              `json:"outbound_fallbacks"`
	ClientSource      string                           `json:"client_source,omitempty"`
	Deployment        store.ConfigManagementDeployment `json:"deployment"`
	Management        serverconfig.ManagedState        `json:"management"`
	ManagedObjects    []serverconfig.ManagedObject     `json:"managed_objects"`
	AccountingPlan    *serverconfig.AccountingPlan     `json:"accounting_plan,omitempty"`
	AccountingError   string                           `json:"accounting_error,omitempty"`
	Agent             core.Agent                       `json:"agent"`
	Config            *core.Config                     `json:"config,omitempty"`
	Catalog           configschema.Catalog             `json:"catalog"`
	Protocols         []serverconfig.Protocol          `json:"protocols"`
	Inbounds          []serverconfig.Input             `json:"inbounds"`
	InboundTargets    []configInboundTargetResource    `json:"inbound_targets"`
	InboundRows       []configInboundRowResource       `json:"inbound_rows"`
	PresentFields     map[string]bool                  `json:"present_fields"`
}

type workspaceRevision struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

type workspaceDeploymentView struct {
	Agent      core.Agent                       `json:"agent"`
	Config     *workspaceRevision               `json:"config,omitempty"`
	Deployment store.ConfigManagementDeployment `json:"deployment"`
}

type configMutationResult struct {
	Config core.Config `json:"config"`
	Task   core.Task   `json:"task"`
}

func (s *Server) listDeployments(w http.ResponseWriter, request *http.Request) {
	deployments, err := s.store.LatestDeployments(request.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deployments)
}

func (s *Server) listAgentConfigs(w http.ResponseWriter, request *http.Request) {
	agentID := request.PathValue("id")
	configs, err := s.store.AgentConfigs(request.Context(), agentID)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, configs)
}

func (s *Server) configCatalog(w http.ResponseWriter, request *http.Request) {
	engine, err := core.ParseEngine(request.PathValue("engine"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	catalog, err := configschema.CatalogFor(engine)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, configCatalogResource{Catalog: catalog, Protocols: serverconfig.Protocols(engine)})
}

func (s *Server) agentConfigWorkspace(w http.ResponseWriter, request *http.Request) {
	engine, err := core.ParseEngine(request.PathValue("engine"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	snapshot := request.PathValue("snapshot")
	compact := snapshot == "" && request.URL.Query().Get("view") == "deployment"
	var agent core.Agent
	var config core.Config
	var deployment store.ConfigManagementDeployment
	var policies []core.MainlandAccessPolicy
	group, ctx := errgroup.WithContext(request.Context())
	group.Go(func() error {
		var err error
		agent, config, deployment, err = s.store.ReadAgentConfigWorkspace(ctx, request.PathValue("id"), engine, !compact)
		return err
	})
	if !compact && engine == core.EngineShadowsocksRust {
		group.Go(func() error {
			var err error
			policies, err = s.store.ListMainlandAccessPolicies(ctx, request.PathValue("id"))
			return err
		})
	}
	if err := group.Wait(); err != nil {
		writeStoreError(w, err)
		return
	}
	if !agentSupportsEngine(agent, engine) {
		writeError(w, http.StatusBadRequest, "agent does not support the requested engine")
		return
	}
	s.redactAgentMetrics(request, &agent)
	if compact {
		view := workspaceDeploymentView{Agent: agent, Deployment: deployment}
		if config.ID != "" {
			view.Config = &workspaceRevision{ID: config.ID, Version: config.Version}
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	catalog, err := configschema.CatalogFor(engine)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var result agentConfigWorkspaceResource
	result = agentConfigWorkspaceResource{
		Agent: agent, Deployment: deployment, Catalog: catalog, Protocols: serverconfig.Protocols(engine),
		Inbounds: []serverconfig.Input{}, PresentFields: map[string]bool{},
		InboundTargets: []configInboundTargetResource{}, InboundRows: []configInboundRowResource{},
	}
	if config.ID != "" || snapshot != "" {
		previewChanged := false
		if snapshot != "" {
			var content string
			content, err = s.store.ReadWorkspaceTaskConfigSnapshot(request.Context(), snapshot, agent.ID, engine)
			if err != nil {
				writeStoreError(w, err)
				return
			}
			previewChanged = content != config.Content
			config.Content = content
			config.AgentID, config.Engine = agent.ID, engine
			if config.Name == "" {
				config.Name = agent.Name + " · " + string(engine)
			}
		}
		result.Config = &config
		inventory, err := serverconfig.DiscoverNativeInbounds(engine, config.Content)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if config.ID != "" {
			result.Management, err = s.store.ConfigManagementState(request.Context(), config.ID, config.Version)
			if err != nil {
				writeStoreError(w, err)
				return
			}
		}
		if previewChanged {
			result.Deployment.State = "pending"
			result.Deployment.TaskID = ""
			result.Deployment.TaskStatus = ""
		}
		processMode, err := s.store.ConfigUsesProcessMetering(request.Context(), agent.ID, config.OwnerID)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		source, sourceErr := config.Content, error(nil)
		if !processMode {
			source, sourceErr = serverconfig.PresetAccountingSource(engine, config.Content)
		}
		if sourceErr != nil && snapshot == "" {
			source, sourceErr = s.presetAccountingSource(request.Context(), config)
		}
		if sourceErr == nil {
			result.SourceContent = source
		} else {
			source = config.Content
		}
		result.ManagedObjects, err = serverconfig.ManagedObjects(engine, source, result.Management)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// Reading a saved plan only needs one verification pass. Stripping and
		// compiling it again tripled this work on every post-save page refresh.
		planBuilder := serverconfig.PrepareAccounting
		if processMode {
			planBuilder = serverconfig.SharedProcessPlan
		}
		plan, planErr := planBuilder(engine, config.Content)
		if !processMode && planErr != nil && engine == core.EngineSingBox {
			plan, planErr = serverconfig.PlanPresetAccounting(engine, config.Content)
		}
		if planErr == nil {
			result.AccountingPlan = &plan
		} else {
			result.AccountingError = planErr.Error()
		}
		result.OutboundBindings, result.OutboundFallbacks = serverconfig.ManagedOutboundBindingTargets(engine, source)
		result.Inbounds = serverconfig.ParseAll(engine, config.Content)
		result.InboundRows = workspaceInboundRows(inventory, result.Inbounds)
		// Selection for restrictions/deletion also includes native named
		// listeners that cannot be reconstructed as a preset form.
		for _, inbound := range serverconfig.DiscoverMainlandAccessPolicies(engine, config.Content) {
			result.InboundTargets = append(result.InboundTargets, configInboundTargetResource{
				Tag: inbound.Tag, Port: inbound.Port, Kind: inbound.Kind,
			})
		}
		if config.ID != "" && snapshot == "" {
			if err := s.hydrateClientMetadata(request.Context(), config, result.Inbounds, result.InboundRows); err != nil {
				writeInternalError(w, err)
				return
			}
		}
		result.ClientSource = workspaceClientSource(agent, config, result.Inbounds)
		if engine == core.EngineShadowsocksRust {
			destination := false
			byKey := make(map[string]core.MainlandAccessPolicy, len(policies))
			for _, policy := range policies {
				destination = destination || policy.BlockMainlandDestination
				byKey[mainlandPolicyKey(agent.ID, engine, policy.Tag, policy.Port)] = policy
			}
			for index := range result.Inbounds {
				policy := byKey[mainlandPolicyKey(agent.ID, engine, result.Inbounds[index].Tag, result.Inbounds[index].Port)]
				result.Inbounds[index].BlockMainlandDestination = destination
				result.Inbounds[index].BlockMainlandSource = policy.BlockMainlandSource
			}
		}
		if err := s.describeInboundActions(request, agent, config, result.Inbounds, result.InboundRows, snapshot == ""); err != nil {
			writeStoreError(w, err)
			return
		}
		for i := range result.Inbounds {
			result.Inbounds[i].RestoreRealityFormDefaults()
		}
		result.PresentFields, err = configschema.RootKeys(engine, config.Content)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// Link a row to an actual projection only after resolving a unique source
// identity. An index is a response-local reference, never an operation target.
func workspaceInboundRows(inventory []serverconfig.NativeInbound, inputs []serverconfig.Input) []configInboundRowResource {
	type sourceLocation struct {
		section string
		index   int
	}
	projections := make(map[sourceLocation]int, len(inputs))
	for index, input := range inputs {
		projections[sourceLocation{input.ProjectionSection, input.ProjectionIndex}] = index
	}
	rows := make([]configInboundRowResource, 0, len(inventory))
	for _, inbound := range inventory {
		row := configInboundRowResource{NativeInbound: inbound}
		if index, ok := projections[sourceLocation{inbound.Section, inbound.SourceIndex}]; ok && inputs[index].Port == inbound.Port {
			row.ProjectionIndex = &index
		}
		rows = append(rows, row)
	}
	return rows
}
