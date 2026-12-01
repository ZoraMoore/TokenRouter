<template>
  <BaseDialog
    :show="show"
    :body-scroll="false"
    :close-on-escape="!showAdvancedSchedulerOverridesModal"
    :title="mode === 'create' ? t('admin.groups.createGroup') : t('admin.groups.editGroup')"
    width="wide"
    @close="handleClose"
  >
    <ContentSkeleton v-if="editDetailLoading" class="p-4" variant="form" />
    <div v-else-if="editDetailError" class="space-y-3 p-4">
      <p role="alert">{{ t('admin.groups.failedToLoad') }}</p>
      <button type="button" class="btn btn-secondary" @click="retryEditGroup">
        {{ t('common.retry') }}
      </button>
    </div>
    <form
      v-else-if="mode === 'create' || editingGroup"
      :id="`${mode}-group-form`"
      novalidate
      class="flex min-h-0 flex-1 flex-col"
      @submit.prevent="handleSubmit"
    >
      <GroupSettingsForm
        ref="settingsRef"
        :mode="mode"
        :model-value="form"
        :options="{
          ...groupSelectOptions,
          probeModels: availabilityProbeModelOptions,
        }"
        :routing-rules="modelRoutingRules"
        :models-list="modelsListState"
        :models-list-status="modelsListStatus"
        :provider-search="{
          keywords: providerSearchKeyword,
          results: providerSearchResults,
          open: showProviderDropdown,
        }"
        :get-rule-key="getRuleSearchKey"
        @patch="patchForm"
        @configure-scheduler="openAdvancedSchedulerOverrides"
        @add-rule="addRoutingRule"
        @remove-rule="removeRoutingRule"
        @rule-pattern="setRulePattern"
        @search-providers="updateProviderSearch"
        @focus-providers="onProviderSearchFocus"
        @select-provider="selectProvider"
        @remove-provider="removeSelectedProvider"
        @load-models="loadModelsListCandidates"
        @models-enabled="setModelsListEnabled(modelsListState, $event)"
        @select-model="(id, value) => toggleModelsListItem(modelsListState, id, value)"
        @select-all-models="selectAllModelsListItems(modelsListState)"
        @invert-models="invertModelsListSelection(modelsListState)"
        @move-model="(from, to) => moveModelsListItem(modelsListState, from, to)"
      />
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" @click="handleClose">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          :form="`${mode}-group-form`"
          :disabled="submitting || !protocolCatalog || (mode === 'edit' && !editingGroup)"
          class="btn btn-primary"
          data-tour="group-form-submit"
        >
          <Icon
            v-if="submitting"
            name="loader"
            size="sm"
            :animate-on-hover="false"
            class="-ml-1 mr-2 h-4 w-4 animate-spin"
          />
          {{
            mode === 'create'
              ? submitting
                ? t('admin.groups.creating')
                : t('common.create')
              : submitting
                ? t('admin.groups.updating')
                : t('common.update')
          }}
        </button>
      </div>
    </template>
  </BaseDialog>

  <GroupAdvancedSchedulerOverridesModal
    :show="showAdvancedSchedulerOverridesModal"
    :model-value="advancedSchedulerOverridesDraft"
    @close="closeAdvancedSchedulerOverrides"
    @save="saveAdvancedSchedulerOverrides"
  />
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { useOnboardingStore } from '@/stores/onboarding'
import { adminAPI } from '@/api/admin'
import { protocolCatalog } from '@/api/admin/protocolCapabilities'
import type {
  AdminGroup,
  AdminGroupOption,
  GroupAdvancedSchedulerOverrides,
} from '@/api/groups.types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ContentSkeleton from '@/components/common/ContentSkeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import GroupAdvancedSchedulerOverridesModal from '@/components/admin/group/GroupAdvancedSchedulerOverridesModal.vue'
import GroupSettingsForm from '@/components/admin/group/GroupSettingsForm.vue'
import type {
  GroupModelRoutingRule,
  GroupRoutingProvider,
  GroupSettingsDraft,
} from '@/components/admin/group/groupSettingsTypes'
import {
  createModelsListState as createInitialModelsListState,
  getAvailabilityProbeCandidateModels,
  invertModelsListSelection,
  moveModelsListItem,
  selectAllModelsListItems,
  setModelsListCandidates,
  setModelsListEnabled,
  toggleModelsListItem,
} from '@/components/admin/group/groupsModelsList'
import {
  createModelsListCandidatesTracker,
  type ModelsListCandidatesStatus,
} from '@/components/admin/group/groupsModelsListCandidates'
import { useKeyedDebouncedSearch } from '@/composables/useKeyedDebouncedSearch'
import { SEARCH_DEBOUNCE_MS } from '@/constants/ui'
import { extractApiErrorMessage } from '@/utils/apiError'
import { createStableObjectKeyResolver } from '@/utils/stableObjectKey'
import {
  buildAvailabilityProbeConfig,
  buildCreateGroupRequest,
  buildGroupFormGroupOptions,
  buildPlaceholderRoutingRules,
  buildUpdateGroupRequest,
  cloneAdvancedSchedulerOverrides,
  createGroupFormDraft,
  hydrateGroupFormDraft,
  hydrateRoutingRulesConcurrently,
  initializeGroupProtocolDefaults,
  isAvailabilityProbeProtocolAvailable,
  resetGroupFormDraft,
} from './groupFormDraft'

// GroupFormModal.vue owns group creation and editing inside one shared dialog.
// In edit mode the group detail endpoint loads the full settings for the selected
// table-row ID. The editor uses placeholder `#id` routing entries while resolving
// provider display names concurrently, keeping the returned settings available
// even before all provider labels arrive.
//
// Model-candidate lookups, routing-rule provider hydration, and per-rule
// debounced provider searches each carry cancellation or sequence guards so
// closing the dialog, switching groups, or deleting a rule discards stale
// responses before they can mutate active editor state. The probe and custom model-list
// sections share one candidate result, requested only when either section needs it.

// Props supplies dialog visibility, editor mode, the target group ID in edit mode,
// and the full group list used to filter fallback and provider-copy options.
interface Props {
  show: boolean // Parent-controlled dialog visibility.
  mode: 'create' | 'edit' // Selected group workflow mode.
  groupId?: number | null // Target group ID in edit mode.
  allGroups: AdminGroupOption[] // Unpaginated group selector entries.
}

const props = withDefaults(defineProps<Props>(), {
  groupId: null,
})

const emit = defineEmits<{
  close: [] // Requests parent dialog dismissal.
  saved: [mode: 'create' | 'edit'] // Notifies parent after create or update succeeds.
}>()

const { t } = useI18n()
const appStore = useAppStore()
const onboardingStore = useOnboardingStore()

// form, modelRoutingRules, and modelsListState hold the active dialog draft.
const form = reactive(createGroupFormDraft())
const modelRoutingRules = ref<GroupModelRoutingRule[]>([])
const modelsListState = reactive(createInitialModelsListState())
const modelsListStatus = ref<ModelsListCandidatesStatus>('idle')
const submitting = ref(false)
const settingsRef = ref<InstanceType<typeof GroupSettingsForm> | null>(null)

// editingGroup holds the loaded settings, with loading and error flags controlling its form slot.
const editingGroup = ref<AdminGroup | null>(null)
const editDetailLoading = ref(false)
const editDetailError = ref(false)
let editDetailController: AbortController | null = null

// editProbeChanged records explicit probe edits so unrelated saves preserve the stored probe.
const editProbeChanged = ref(false)

// protocolDefaultsPending tracks whether a create draft still awaits initial
// protocol-catalog loading before applying catalog defaults once.
const protocolDefaultsPending = ref(!initializeGroupProtocolDefaults(form, protocolCatalog.value))

// showAdvancedSchedulerOverridesModal and advancedSchedulerOverridesDraft
// isolate nested scheduler parameter edits until confirmed.
const showAdvancedSchedulerOverridesModal = ref(false)
const advancedSchedulerOverridesDraft = ref<GroupAdvancedSchedulerOverrides>({})

// editorSession and routingRulesTouched protect later openings and rule edits from
// hydration or save callbacks that still hold the previous draft's identity.
let editorSession = 0
let routingRulesTouched = false

// modelsListCandidatesTracker rejects out-of-order model candidate responses.
const modelsListCandidatesTracker = createModelsListCandidatesTracker()
// modelsListController cancels the current candidate request when its editor session closes.
let modelsListController: AbortController | null = null

// resolveRuleKey and getRuleSearchKey assign stable search keys to routing rule objects.
const resolveRuleKey = createStableObjectKeyResolver<GroupModelRoutingRule>('group-rule')
const getRuleSearchKey = (rule: GroupModelRoutingRule) => `${props.mode}-${resolveRuleKey(rule)}`

// Keyed search maps hold query text, suggestions, and dropdown visibility per rule.
const providerSearchKeyword = ref<Record<string, string>>({})
const providerSearchResults = ref<Record<string, GroupRoutingProvider[]>>({})
const showProviderDropdown = ref<Record<string, boolean>>({})

// clearProviderSearchStateByKey removes search state for a single deleted rule.
const clearProviderSearchStateByKey = (key: string) => {
  delete providerSearchKeyword.value[key]
  delete providerSearchResults.value[key]
  delete showProviderDropdown.value[key]
}

// clearAllProviderSearchState resets all rule search maps when closing or switching drafts.
const clearAllProviderSearchState = () => {
  providerSearchKeyword.value = {}
  providerSearchResults.value = {}
  showProviderDropdown.value = {}
}

// providerSearchRunner debounces per-rule provider queries and cancels superseded requests.
const providerSearchRunner = useKeyedDebouncedSearch<GroupRoutingProvider[]>({
  delay: SEARCH_DEBOUNCE_MS,
  search: async (keyword, { signal }) => {
    const res = await adminAPI.providers.list(1, 20, { search: keyword }, { signal })
    return res.items.map((provider) => ({ id: provider.id, name: provider.name }))
  },
  onSuccess: (key, result) => {
    providerSearchResults.value[key] = result
  },
  onError: (key) => {
    // Clear stale suggestions when a keyed lookup fails.
    providerSearchResults.value[key] = []
  },
})

// groupSelectOptions computes copy-source and fallback options, excluding the
// edited group from self-referential choices in edit mode.
const groupSelectOptions = computed(() =>
  buildGroupFormGroupOptions(props.allGroups, t, props.groupId),
)

// buildAvailabilityProbeModelOptions returns deduplicated choices after the empty option.
// Include the saved selection even when it is absent from candidates so administrators can see
// which model they need to replace when editing an existing probe.
function buildAvailabilityProbeModelOptions(models: string[], selected: string) {
  const seen = new Set<string>([''])
  const options = [{ value: '', label: t('admin.groups.availabilityProbe.selectModel') }]
  if (selected && !models.includes(selected)) {
    options.push({ value: selected, label: selected })
    seen.add(selected)
  }
  for (const raw of models) {
    const model = raw.trim()
    if (!model || seen.has(model)) continue
    seen.add(model)
    options.push({ value: model, label: model })
  }
  return options
}

const availabilityProbeModelOptions = computed(() =>
  buildAvailabilityProbeModelOptions(
    form.availability_probe_enabled ? getAvailabilityProbeCandidateModels(modelsListState) : [],
    form.availability_probe_model_id,
  ),
)

watch(protocolCatalog, (catalog) => {
  if (catalog && protocolDefaultsPending.value && props.mode === 'create') {
    initializeGroupProtocolDefaults(form, catalog)
    protocolDefaultsPending.value = false
  }
})

// resetModelsListState restores modelsListState in place from optional saved configuration.
function resetModelsListState(config?: Parameters<typeof createInitialModelsListState>[0]) {
  Object.assign(modelsListState, createInitialModelsListState(config))
}

// loadModelsListCandidates shares a single lookup across probe and custom model-list controls.
// A ready response, including an empty list, stays valid for this dialog session. Retrying
// after failure starts a new request, and the session check keeps a late completion from
// restoring candidates after a close or group switch.
async function loadModelsListCandidates() {
  if (!props.show || modelsListStatus.value === 'loading' || modelsListStatus.value === 'ready')
    return
  const groupID = props.mode === 'create' ? 0 : editingGroup.value?.id
  if (groupID === undefined) return
  const request = { mode: props.mode, groupID }
  const requestID = modelsListCandidatesTracker.next(request)
  const controller = new AbortController()
  modelsListController = controller
  modelsListStatus.value = 'loading'
  try {
    const models = await adminAPI.groups.getModelsListCandidates(groupID, controller.signal)
    if (!modelsListCandidatesTracker.isCurrent(requestID, request)) return
    setModelsListCandidates(modelsListState, models)
    modelsListStatus.value = 'ready'
  } catch {
    // Keep the current selection and allow retry because a transport error gives no evidence
    // about which models the server supports.
    if (modelsListCandidatesTracker.isCurrent(requestID, request)) {
      modelsListStatus.value = 'error'
    }
  } finally {
    if (modelsListController === controller) {
      modelsListController = null
    }
  }
}

// resetEditorDraft cancels pending searches, invalidates background hydrations,
// and restores clean creation defaults on the shared draft.
function resetEditorDraft() {
  // Invalidate both candidate modes and cancel pending reads before clearing the old draft.
  // Some request substitutes can still resolve after abort, so their captured identities also
  // need to be invalidated before the next session starts.
  editorSession += 1
  editDetailController?.abort()
  editDetailController = null
  editDetailLoading.value = false
  editDetailError.value = false
  editingGroup.value = null
  editProbeChanged.value = false
  modelsListCandidatesTracker.invalidate('create')
  modelsListCandidatesTracker.invalidate('edit')
  modelsListController?.abort()
  modelsListController = null
  modelsListStatus.value = 'idle'
  routingRulesTouched = false
  modelRoutingRules.value.forEach((rule) => {
    providerSearchRunner.clearKey(getRuleSearchKey(rule))
  })
  providerSearchRunner.clearAll()
  clearAllProviderSearchState()
  protocolDefaultsPending.value = !resetGroupFormDraft(form, protocolCatalog.value)
  settingsRef.value?.resetValidation()
  resetModelsListState()
  modelRoutingRules.value = []
  closeAdvancedSchedulerOverrides()
}

// startEditSession loads the existing configuration into this edit session. Routing rules start
// with saved provider IDs, so pending label lookups do not delay form input. When a submission
// edits the rule set before labels arrive, those edits take precedence over background results.
function startEditSession(targetGroup: AdminGroup) {
  const session = editorSession
  routingRulesTouched = false
  providerSearchRunner.clearAll()
  clearAllProviderSearchState()
  protocolDefaultsPending.value = false
  hydrateGroupFormDraft(form, targetGroup)
  settingsRef.value?.resetValidation()
  resetModelsListState(targetGroup.models_list_config)
  modelRoutingRules.value = buildPlaceholderRoutingRules(targetGroup.model_routing)
  void hydrateRoutingRulesConcurrently(
    targetGroup.model_routing,
    (id) => adminAPI.providers.getById(id),
    () =>
      props.show &&
      props.mode === 'edit' &&
      props.groupId === targetGroup.id &&
      editorSession === session &&
      !routingRulesTouched,
  ).then((resolved) => {
    if (resolved) {
      modelRoutingRules.value = resolved
    }
  })
}

// loadEditGroup requests full editor data after a lightweight table row opens the dialog.
// Keep inputs disabled while fetching, allow retry when the detail request fails, and apply
// only the controller that still owns this editor. A late closed or superseded request cannot
// replace a newly opened group's draft or clear that group's loading state.
async function loadEditGroup(id: number) {
  editDetailController?.abort()
  const controller = new AbortController()
  editDetailController = controller
  editDetailLoading.value = true
  editDetailError.value = false
  try {
    const group = await adminAPI.groups.getById(id, { signal: controller.signal })
    if (editDetailController !== controller || !props.show || props.groupId !== id) return
    startEditSession(group)
    editingGroup.value = group
  } catch {
    if (editDetailController === controller) editDetailError.value = true
  } finally {
    if (editDetailController === controller) {
      editDetailController = null
      editDetailLoading.value = false
    }
  }
}

// retryEditGroup requests detail again for the currently selected editor target.
const retryEditGroup = () => {
  if (props.groupId !== null) void loadEditGroup(props.groupId)
}

watch(
  [() => props.show, () => props.mode, () => props.groupId],
  ([show, mode, groupId]) => {
    resetEditorDraft()
    if (show && mode === 'edit' && groupId !== null) void loadEditGroup(groupId)
  },
  { immediate: true },
)

// openAdvancedSchedulerOverrides copies current scheduler overrides into the nested modal draft.
const openAdvancedSchedulerOverrides = () => {
  advancedSchedulerOverridesDraft.value = cloneAdvancedSchedulerOverrides(
    form.advanced_scheduler_overrides,
  )
  showAdvancedSchedulerOverridesModal.value = true
}

// closeAdvancedSchedulerOverrides hides the nested scheduler parameter dialog.
function closeAdvancedSchedulerOverrides() {
  showAdvancedSchedulerOverridesModal.value = false
}

// saveAdvancedSchedulerOverrides commits nested scheduler overrides back into the form draft.
const saveAdvancedSchedulerOverrides = (value: GroupAdvancedSchedulerOverrides) => {
  form.advanced_scheduler_overrides = cloneAdvancedSchedulerOverrides(value)
  closeAdvancedSchedulerOverrides()
}

// updateProviderSearch records a rule's search keyword and triggers its debounced lookup.
const updateProviderSearch = (rule: GroupModelRoutingRule, keyword: string) => {
  const key = getRuleSearchKey(rule)
  providerSearchKeyword.value[key] = keyword
  providerSearchRunner.trigger(key, keyword)
}

// onProviderSearchFocus opens a rule's dropdown and triggers an initial lookup when empty.
const onProviderSearchFocus = (rule: GroupModelRoutingRule) => {
  const key = getRuleSearchKey(rule)
  showProviderDropdown.value[key] = true
  if (!providerSearchResults.value[key]?.length) {
    providerSearchRunner.trigger(key, providerSearchKeyword.value[key] || '')
  }
}

// selectProvider adds a unique provider to a routing rule and closes its dropdown.
const selectProvider = (rule: GroupModelRoutingRule, provider: GroupRoutingProvider) => {
  if (!rule) return
  routingRulesTouched = true
  if (!rule.providers.some((existing) => existing.id === provider.id)) {
    rule.providers.push(provider)
  }
  const key = getRuleSearchKey(rule)
  providerSearchKeyword.value[key] = ''
  showProviderDropdown.value[key] = false
}

// removeSelectedProvider removes a provider chip from the specified routing rule.
const removeSelectedProvider = (rule: GroupModelRoutingRule, providerId: number) => {
  if (!rule) return
  routingRulesTouched = true
  rule.providers = rule.providers.filter((provider) => provider.id !== providerId)
}

// setRulePattern updates a routing rule's model pattern and marks rules edited.
const setRulePattern = (rule: GroupModelRoutingRule, value: string) => {
  routingRulesTouched = true
  rule.pattern = value
}

// addRoutingRule appends an empty model routing rule to the active draft.
const addRoutingRule = () => {
  routingRulesTouched = true
  modelRoutingRules.value.push({ pattern: '', providers: [] })
}

// removeRoutingRule cancels pending searches for a rule before removing it from the draft.
const removeRoutingRule = (rule: GroupModelRoutingRule) => {
  const index = modelRoutingRules.value.indexOf(rule)
  if (index === -1) return
  routingRulesTouched = true
  const key = getRuleSearchKey(rule)
  // Invalidate pending search work before clearing state so late responses cannot recreate entries.
  providerSearchRunner.clearKey(key)
  clearProviderSearchStateByKey(key)
  modelRoutingRules.value.splice(index, 1)
}

// patchForm applies the emitted draft fields and detects explicit probe edits. The update
// request can omit the probe altogether when the administrator changes only other settings.
function patchForm(patch: Partial<GroupSettingsDraft>) {
  if (Object.keys(patch).some((key) => key.startsWith('availability_probe_'))) {
    editProbeChanged.value = true
  }
  Object.assign(form, patch)
}

// handleClose requests parent dismissal; the show watcher resets draft state once closed.
const handleClose = () => {
  emit('close')
}

// validateForm checks required inputs and verifies that enabled model features have candidate
// data before saving. A saved, untouched probe skips candidate checks during unrelated edits.
// A protocol that becomes unavailable still blocks saving because it conflicts with the group's
// active admission rules. Reveal the field requiring attention even if its tab is hidden.
async function validateForm(): Promise<boolean> {
  if (settingsRef.value && !(await settingsRef.value.validate())) return false
  if (!form.name.trim()) {
    appStore.showError(t('admin.groups.nameRequired'))
    await settingsRef.value?.revealField('[data-group-field="name"]')
    return false
  }
  const creating = props.mode === 'create'
  const configureModels = modelsListState.enabled && (creating || modelsListState.modified)
  const configureProbe = form.availability_probe_enabled && (creating || editProbeChanged.value)
  if ((configureModels || configureProbe) && modelsListStatus.value !== 'ready') {
    appStore.showError(
      t(
        modelsListStatus.value === 'error'
          ? 'admin.groups.modelsList.loadFailed'
          : 'admin.groups.modelsList.loading',
      ),
    )
    await settingsRef.value?.revealField(
      configureModels ? '[data-group-field="models-list"]' : '[data-group-field="probe-model"]',
    )
    return false
  }
  if (
    configureProbe &&
    !getAvailabilityProbeCandidateModels(modelsListState).includes(
      form.availability_probe_model_id.trim(),
    )
  ) {
    appStore.showError(t('admin.groups.availabilityProbe.modelRequired'))
    await settingsRef.value?.revealField('[data-group-field="probe-model"]')
    return false
  }
  try {
    if (
      creating ||
      editProbeChanged.value ||
      (form.availability_probe_enabled &&
        !isAvailabilityProbeProtocolAvailable(form, protocolCatalog.value))
    ) {
      buildAvailabilityProbeConfig(form, protocolCatalog.value, t)
    }
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error))
    await settingsRef.value?.revealField(
      !isAvailabilityProbeProtocolAvailable(form, protocolCatalog.value)
        ? '[data-group-field="probe-protocol"]'
        : form.availability_probe_model_id.trim()
          ? '[data-group-field="probe-prompt"]'
          : '[data-group-field="probe-model"]',
    )
    return false
  }
  return true
}

// handleSubmit validates and saves the current draft. The response refreshes the group list
// even if the dialog closed during the request, and only the submitting editor session may
// dismiss or reset itself after a successful save.
const handleSubmit = async () => {
  const mode = props.mode
  const group = editingGroup.value
  const session = editorSession
  if (mode === 'edit' && !group) return
  if (!protocolCatalog.value || submitting.value || !(await validateForm())) return
  if (submitting.value || !props.show || editorSession !== session) return

  submitting.value = true
  try {
    if (mode === 'create') {
      const requestData = buildCreateGroupRequest(
        form,
        modelRoutingRules.value,
        modelsListState,
        protocolCatalog.value,
        t,
      )
      await adminAPI.groups.create(requestData)
    } else if (group) {
      const availabilityProbeConfig = editProbeChanged.value
        ? buildAvailabilityProbeConfig(form, protocolCatalog.value, t)
        : undefined
      const payload = buildUpdateGroupRequest(
        form,
        modelRoutingRules.value,
        modelsListState,
        availabilityProbeConfig,
      )
      await adminAPI.groups.update(group.id, payload)
    }

    appStore.showSuccess(
      t(mode === 'create' ? 'admin.groups.groupCreated' : 'admin.groups.groupUpdated'),
    )
    if (editorSession === session) {
      emit('close')
    }
    emit('saved', mode)
    if (mode === 'create' && onboardingStore.isCurrentStep('[data-tour="group-form-submit"]')) {
      onboardingStore.nextStep(500)
    }
  } catch (error: unknown) {
    const fallbackKey =
      mode === 'create' ? 'admin.groups.failedToCreate' : 'admin.groups.failedToUpdate'
    appStore.showError(extractApiErrorMessage(error, t(fallbackKey)))
    console.error(`Error ${mode === 'create' ? 'creating' : 'updating'} group:`, error)
  } finally {
    submitting.value = false
  }
}

// handleClickOutside closes open provider search dropdowns when clicking outside search inputs.
const handleClickOutside = (event: MouseEvent) => {
  if (!props.show) return
  const target = event.target as HTMLElement | null
  if (!target?.closest('.provider-search-container')) {
    Object.keys(showProviderDropdown.value).forEach((key) => {
      showProviderDropdown.value[key] = false
    })
  }
}

onMounted(() => {
  document.addEventListener('click', handleClickOutside)
})

onUnmounted(() => {
  document.removeEventListener('click', handleClickOutside)
  resetEditorDraft()
})
</script>
