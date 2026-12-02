package kubeargs

// The flags and commands of kubectl v1.31.0, the kubectl in the connector image, read from each
// command's --help and probed against the binary (does the flag take the next word as its
// value?). Update them from the new kubectl's help when KUBECTL_VERSION moves: a flag missing
// here is refused, so a stale table fails closed.

// flagSet lists a command's own flags as long/short words ("filename/f"): value flags take the
// next word when written without "="; boolean flags never do (that includes optional-value
// flags such as --dry-run, which pflag gives a default when no "=" follows).
type flagSet struct{ value, boolean string }

// globalFlags are kubectl's global options (`kubectl options`) and cobra's --help: every command has them.
var globalFlags = flagSet{
	value: `as as-group as-uid cache-dir certificate-authority client-certificate client-key cluster context
		kubeconfig log-flush-frequency namespace/n password profile profile-output request-timeout
		server/s tls-server-name token user username v/v vmodule`,
	boolean: `disable-compression help/h insecure-skip-tls-verify match-server-version warnings-as-errors`,
}

// commandFlags are each command path's own flags. The paths under the verbs Check refuses
// (cp, proxy, plugin, config, kustomize, edit) are left out: their flags are never read.
var commandFlags = map[string]flagSet{
	"create": {
		value: `field-manager filename/f kustomize/k output/o raw selector/l template`,
		boolean: `allow-missing-template-keys dry-run edit recursive/R save-config show-managed-fields validate
			windows-line-endings`,
	},
	"create clusterrole": {
		value:   `aggregation-rule field-manager non-resource-url output/o resource resource-name template verb`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create clusterrolebinding": {
		value:   `clusterrole field-manager group output/o serviceaccount template user`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create configmap": {
		value:   `field-manager from-env-file from-file from-literal output/o template`,
		boolean: `allow-missing-template-keys append-hash dry-run save-config show-managed-fields validate`,
	},
	"create cronjob": {
		value:   `field-manager image output/o restart schedule template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create deployment": {
		value:   `field-manager image output/o port replicas/r template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create ingress": {
		value:   `annotation class default-backend field-manager output/o rule template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create job": {
		value:   `field-manager from image output/o template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create namespace": {
		value:   `field-manager output/o template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create poddisruptionbudget": {
		value:   `field-manager max-unavailable min-available output/o selector template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create priorityclass": {
		value:   `description field-manager output/o preemption-policy template value`,
		boolean: `allow-missing-template-keys dry-run global-default save-config show-managed-fields validate`,
	},
	"create quota": {
		value:   `field-manager hard output/o scopes template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create role": {
		value:   `field-manager output/o resource resource-name template verb`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create rolebinding": {
		value:   `clusterrole field-manager group output/o role serviceaccount template user`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create secret": {},
	"create secret docker-registry": {
		value: `docker-email docker-password docker-server docker-username field-manager from-file output/o
			template`,
		boolean: `allow-missing-template-keys append-hash dry-run save-config show-managed-fields validate`,
	},
	"create secret generic": {
		value:   `field-manager from-env-file from-file from-literal output/o template type`,
		boolean: `allow-missing-template-keys append-hash dry-run save-config show-managed-fields validate`,
	},
	"create secret tls": {
		value:   `cert field-manager key output/o template`,
		boolean: `allow-missing-template-keys append-hash dry-run save-config show-managed-fields validate`,
	},
	"create service": {},
	"create service clusterip": {
		value:   `clusterip field-manager output/o tcp template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create service externalname": {
		value:   `external-name field-manager output/o tcp template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create service loadbalancer": {
		value:   `field-manager output/o tcp template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create service nodeport": {
		value:   `field-manager node-port output/o tcp template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create serviceaccount": {
		value:   `field-manager output/o template`,
		boolean: `allow-missing-template-keys dry-run save-config show-managed-fields validate`,
	},
	"create token": {
		value:   `audience bound-object-kind bound-object-name bound-object-uid duration output/o template`,
		boolean: `allow-missing-template-keys show-managed-fields`,
	},
	"expose": {
		value: `cluster-ip external-ip field-manager filename/f kustomize/k labels/l load-balancer-ip name
			output/o override-type overrides port protocol selector session-affinity target-port template
			type`,
		boolean: `allow-missing-template-keys dry-run recursive/R save-config show-managed-fields`,
	},
	"run": {
		value: `annotations env field-manager filename/f grace-period image image-pull-policy kustomize/k
			labels/l output/o override-type overrides pod-running-timeout port restart template timeout`,
		boolean: `allow-missing-template-keys attach cascade command dry-run expose force leave-stdin-open
			privileged quiet/q recursive/R rm save-config show-managed-fields stdin/i tty/t wait`,
	},
	"set": {},
	"set env": {
		value: `containers/c env/e field-manager filename/f from keys kustomize/k output/o prefix selector/l
			template`,
		boolean: `all allow-missing-template-keys dry-run list local overwrite recursive/R resolve
			show-managed-fields`,
	},
	"set image": {
		value:   `field-manager filename/f kustomize/k output/o selector/l template`,
		boolean: `all allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"set resources": {
		value:   `containers/c field-manager filename/f kustomize/k limits output/o requests selector/l template`,
		boolean: `all allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"set selector": {
		value:   `field-manager filename/f output/o resource-version template`,
		boolean: `all allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"set serviceaccount": {
		value:   `field-manager filename/f kustomize/k output/o template`,
		boolean: `all allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"set subject": {
		value:   `field-manager filename/f group kustomize/k output/o selector/l serviceaccount template user`,
		boolean: `all allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"explain": {
		value:   `api-version output`,
		boolean: `recursive`,
	},
	"get": {
		value: `chunk-size field-selector filename/f kustomize/k label-columns/L output/o raw selector/l sort-by
			subresource template`,
		boolean: `all-namespaces/A allow-missing-template-keys ignore-not-found no-headers output-watch-events
			recursive/R server-print show-kind show-labels show-managed-fields watch-only watch/w`,
	},
	"delete": {
		value:   `field-selector filename/f grace-period kustomize/k output/o raw selector/l timeout`,
		boolean: `all all-namespaces/A cascade dry-run force ignore-not-found interactive/i now recursive/R wait`,
	},
	"rollout": {},
	"rollout history": {
		value:   `filename/f kustomize/k output/o revision selector/l template`,
		boolean: `allow-missing-template-keys recursive/R show-managed-fields`,
	},
	"rollout pause": {
		value:   `field-manager filename/f kustomize/k output/o selector/l template`,
		boolean: `allow-missing-template-keys recursive/R show-managed-fields`,
	},
	"rollout restart": {
		value:   `field-manager filename/f kustomize/k output/o selector/l template`,
		boolean: `allow-missing-template-keys recursive/R show-managed-fields`,
	},
	"rollout resume": {
		value:   `field-manager filename/f kustomize/k output/o selector/l template`,
		boolean: `allow-missing-template-keys recursive/R show-managed-fields`,
	},
	"rollout status": {
		value:   `filename/f kustomize/k revision selector/l timeout`,
		boolean: `recursive/R watch/w`,
	},
	"rollout undo": {
		value:   `filename/f kustomize/k output/o selector/l template to-revision`,
		boolean: `allow-missing-template-keys dry-run recursive/R show-managed-fields`,
	},
	"scale": {
		value: `current-replicas filename/f kustomize/k output/o replicas resource-version selector/l template
			timeout`,
		boolean: `all allow-missing-template-keys dry-run recursive/R show-managed-fields`,
	},
	"autoscale": {
		value:   `cpu-percent field-manager filename/f kustomize/k max min name output/o template`,
		boolean: `allow-missing-template-keys dry-run recursive/R save-config show-managed-fields`,
	},
	"certificate": {},
	"certificate approve": {
		value:   `filename/f kustomize/k output/o template`,
		boolean: `allow-missing-template-keys force recursive/R show-managed-fields`,
	},
	"certificate deny": {
		value:   `filename/f kustomize/k output/o template`,
		boolean: `allow-missing-template-keys force recursive/R show-managed-fields`,
	},
	"cluster-info": {},
	"cluster-info dump": {
		value:   `namespaces output-directory output/o pod-running-timeout template`,
		boolean: `all-namespaces/A allow-missing-template-keys show-managed-fields`,
	},
	"top": {},
	"top node": {
		value:   `selector/l sort-by`,
		boolean: `no-headers show-capacity use-protocol-buffers`,
	},
	"top pod": {
		value:   `field-selector selector/l sort-by`,
		boolean: `all-namespaces/A containers no-headers sum use-protocol-buffers`,
	},
	"cordon": {
		value:   `selector/l`,
		boolean: `dry-run`,
	},
	"uncordon": {
		value:   `selector/l`,
		boolean: `dry-run`,
	},
	"drain": {
		value:   `chunk-size grace-period pod-selector selector/l skip-wait-for-delete-timeout timeout`,
		boolean: `delete-emptydir-data disable-eviction dry-run force ignore-daemonsets`,
	},
	"taint": {
		value:   `field-manager output/o selector/l template`,
		boolean: `all allow-missing-template-keys dry-run overwrite show-managed-fields validate`,
	},
	"describe": {
		value:   `chunk-size filename/f kustomize/k selector/l`,
		boolean: `all-namespaces/A recursive/R show-events`,
	},
	"logs": {
		value: `container/c limit-bytes max-log-requests pod-running-timeout selector/l since since-time tail`,
		boolean: `all-containers all-pods follow/f ignore-errors insecure-skip-tls-verify-backend prefix
			previous/p timestamps`,
	},
	"attach": {
		value:   `container/c pod-running-timeout`,
		boolean: `quiet/q stdin/i tty/t`,
	},
	"exec": {
		value:   `container/c filename/f pod-running-timeout`,
		boolean: `quiet/q stdin/i tty/t`,
	},
	"port-forward": {
		value: `address pod-running-timeout`,
	},
	"auth": {},
	"auth can-i": {
		value:   `subresource`,
		boolean: `all-namespaces/A list no-headers quiet/q`,
	},
	"auth reconcile": {
		value: `filename/f kustomize/k output/o template`,
		boolean: `allow-missing-template-keys dry-run recursive/R remove-extra-permissions remove-extra-subjects
			show-managed-fields`,
	},
	"auth whoami": {
		value:   `output/o template`,
		boolean: `allow-missing-template-keys show-managed-fields`,
	},
	"debug": {
		value: `container/c copy-to custom env filename/f image image-pull-policy profile set-image target`,
		boolean: `arguments-only attach keep-annotations keep-init-containers keep-labels keep-liveness
			keep-readiness keep-startup quiet/q replace same-node share-processes stdin/i tty/t`,
	},
	"events": {
		value:   `chunk-size for output/o template types`,
		boolean: `all-namespaces/A allow-missing-template-keys no-headers show-managed-fields watch/w`,
	},
	"diff": {
		value:   `concurrency field-manager filename/f kustomize/k prune-allowlist selector/l`,
		boolean: `force-conflicts prune recursive/R server-side show-managed-fields`,
	},
	"apply": {
		value: `field-manager filename/f grace-period kustomize/k output/o prune-allowlist selector/l template
			timeout`,
		boolean: `all allow-missing-template-keys cascade dry-run force force-conflicts openapi-patch overwrite
			prune recursive/R server-side show-managed-fields validate wait`,
	},
	"apply edit-last-applied": {
		value:   `field-manager filename/f kustomize/k output/o template`,
		boolean: `allow-missing-template-keys recursive/R show-managed-fields validate windows-line-endings`,
	},
	"apply set-last-applied": {
		value:   `filename/f output/o template`,
		boolean: `allow-missing-template-keys create-annotation dry-run show-managed-fields`,
	},
	"apply view-last-applied": {
		value:   `filename/f kustomize/k output/o selector/l`,
		boolean: `all recursive/R`,
	},
	"patch": {
		value:   `field-manager filename/f kustomize/k output/o patch-file patch/p subresource template type`,
		boolean: `allow-missing-template-keys dry-run local recursive/R show-managed-fields`,
	},
	"replace": {
		value: `field-manager filename/f grace-period kustomize/k output/o raw subresource template timeout`,
		boolean: `allow-missing-template-keys cascade dry-run force recursive/R save-config show-managed-fields
			validate wait`,
	},
	"wait": {
		value:   `field-selector filename/f for output/o selector/l template timeout`,
		boolean: `all all-namespaces/A allow-missing-template-keys local recursive/R show-managed-fields`,
	},
	"label": {
		value: `field-manager field-selector filename/f kustomize/k output/o resource-version selector/l
			template`,
		boolean: `all all-namespaces/A allow-missing-template-keys dry-run list local overwrite recursive/R
			show-managed-fields`,
	},
	"annotate": {
		value: `field-manager field-selector filename/f kustomize/k output/o resource-version selector/l
			template`,
		boolean: `all all-namespaces/A allow-missing-template-keys dry-run list local overwrite recursive/R
			show-managed-fields`,
	},
	"completion": {},
	"api-resources": {
		value:   `api-group categories output/o sort-by verbs`,
		boolean: `cached namespaced no-headers`,
	},
	"api-versions": {},
	"version": {
		value:   `output/o`,
		boolean: `client`,
	},
}

// subcommands lists each command path's subcommands; "" is kubectl itself, plus its help and
// options commands, which the help lists apart.
var subcommands = map[string]string{
	"": `create expose run set explain get edit delete rollout scale autoscale certificate cluster-info
		top cordon uncordon drain taint describe logs attach exec port-forward proxy cp auth debug
		events diff apply patch replace wait kustomize label annotate completion api-resources
		api-versions config plugin version help options`,
	"create": `clusterrole clusterrolebinding configmap cronjob deployment ingress job namespace
		poddisruptionbudget priorityclass quota role rolebinding secret service serviceaccount token`,
	"create secret":  `docker-registry generic tls`,
	"create service": `clusterip externalname loadbalancer nodeport`,
	"set":            `env image resources selector serviceaccount subject`,
	"rollout":        `history pause restart resume status undo`,
	"certificate":    `approve deny`,
	"cluster-info":   `dump`,
	"top":            `node pod`,
	"auth":           `can-i reconcile whoami`,
	"apply":          `edit-last-applied set-last-applied view-last-applied`,
}

// aliases maps each subcommand alias ("Aliases:" in --help) under its parent path to the name.
var aliases = map[string]string{
	"create cj":            "cronjob",
	"create cm":            "configmap",
	"create deploy":        "deployment",
	"create ing":           "ingress",
	"create ns":            "namespace",
	"create pc":            "priorityclass",
	"create pdb":           "poddisruptionbudget",
	"create resourcequota": "quota",
	"create sa":            "serviceaccount",
	"create svc":           "service",
	"set sa":               "serviceaccount",
	"top no":               "node",
	"top nodes":            "node",
	"top po":               "pod",
	"top pods":             "pod",
}
