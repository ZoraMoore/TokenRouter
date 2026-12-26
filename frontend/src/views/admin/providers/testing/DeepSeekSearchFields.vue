<template>
  <div class="space-y-4">
    <div class="space-y-1.5">
      <label for="provider-test-search-type" class="input-label">
        {{ t('admin.providers.deepseekToolTest.searchType') }}
      </label>
      <Select
        id="provider-test-search-type"
        v-model="mode"
        :options="modes"
        :disabled="disabled"
        data-testid="provider-test-search-type"
      />
    </div>
    <template v-if="mode === 'image_to_image'">
      <div class="space-y-1.5">
        <label for="provider-test-search-url" class="input-label">
          {{ t('admin.providers.deepseekToolTest.imageUrl') }}
        </label>
        <input
          id="provider-test-search-url"
          v-model.trim="address"
          type="url"
          class="input"
          placeholder="https://…"
          :disabled="disabled || hasFile"
          :class="{ 'input-error': invalidUrl }"
          data-testid="provider-test-search-url"
        />
        <p v-if="invalidUrl" class="text-xs text-red-600 dark:text-red-400">
          {{ t('admin.providers.deepseekToolTest.invalidImageUrl') }}
        </p>
      </div>
      <div class="space-y-2">
        <label class="flex items-center gap-2 text-sm">
          <input
            v-model="crop"
            type="checkbox"
            :disabled="disabled"
            data-testid="provider-test-search-crop"
          />
          {{ t('admin.providers.deepseekToolTest.crop') }}
        </label>
        <template v-if="crop">
          <div class="grid grid-cols-2 gap-2">
            <label v-for="edge in edges" :key="edge" class="input-label">
              {{ t(`admin.providers.deepseekToolTest.${edge}`) }}
              <input
                v-model.number="region[edge]"
                type="number"
                min="0"
                max="1"
                step="any"
                class="input mt-1"
                :disabled="disabled"
                :data-testid="`provider-test-search-${edge}`"
              />
            </label>
          </div>
          <p v-if="invalidRegion" class="text-xs text-red-600 dark:text-red-400">
            {{ t('admin.providers.deepseekToolTest.invalidRegion') }}
          </p>
          <p v-else class="input-hint">{{ t('admin.providers.deepseekToolTest.regionHint') }}</p>
        </template>
      </div>
    </template>
    <label class="flex items-center gap-2 text-sm">
      <input
        v-model="needContent"
        type="checkbox"
        :disabled="disabled"
        data-testid="provider-test-search-content"
      />
      {{ t('admin.providers.deepseekToolTest.needContent') }}
    </label>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import type { DeepSeekToolTestInput } from './providerTestRun'

/**
 * DeepSeekSearchFields.vue collects the standalone search mode, optional image URL and
 * normalized crop. The enclosing dialog owns the uploaded file and query text, which are
 * shared with other standalone tools. Only one active image source may reach a request.
 *
 * A mode change resets the URL and crop so a previous image does not accompany a text
 * search. Each emitted value contains only fields accepted by the selected mode. The
 * parent controls the submission button using both this form's validity and its own
 * upload checks.
 */

// The dialog disables changes during a run and provides file ownership to prevent two
// simultaneous image sources from reaching the saved probe parameters.
defineProps<{
  disabled: boolean // test in progress
  hasFile: boolean // an upload owns the image source
}>()
// Every input snapshot carries its validation result so the parent never combines
// a new mode with the preceding crop's successful validation.
const emit = defineEmits<{
  change: [input: DeepSeekToolTestInput, valid: boolean]
}>()
// Display labels follow the active language while the wire values stay stable.
const { t } = useI18n()
const modes = computed(() => [
  { value: 'text', label: t('admin.providers.deepseekToolTest.webSearch') },
  { value: 'text_to_image', label: t('admin.providers.deepseekToolTest.textToImage') },
  { value: 'image_to_image', label: t('admin.providers.deepseekToolTest.imageToImage') },
])
// The selected mode controls whether address and crop settings participate in
// emitted input. The content flag applies to all three search modes.
const mode = ref<NonNullable<DeepSeekToolTestInput['search_type']>>('text')
const address = ref('')
const needContent = ref(false)
const crop = ref(false)
// The normalized rectangle defaults to the complete image until cropping is enabled.
const edges = ['x_min', 'y_min', 'x_max', 'y_max'] as const
const fullImage = { x_min: 0, y_min: 0, x_max: 1, y_max: 1 }
const region = ref({ ...fullImage })

// Empty input leaves file selection to the dialog. A supplied URL must be
// usable by the upstream service without forwarding embedded credentials.
const invalidUrl = computed(() => {
  if (!address.value) return false
  try {
    const url = new URL(address.value)
    return (
      !/^https?:\/\//i.test(address.value) ||
      /\s/.test(address.value) ||
      !!url.username ||
      !!url.password ||
      Array.from(address.value).length > 8192
    )
  } catch {
    return true
  }
})
// Both axes must fit the unit square and enclose a positive area. Disabled
// coordinates do not participate in request validation or emission.
const invalidRegion = computed(() => {
  if (!crop.value) return false
  const { x_min, y_min, x_max, y_max } = region.value
  return (
    edges.some(
      (edge) =>
        !Number.isFinite(region.value[edge]) || region.value[edge] < 0 || region.value[edge] > 1,
    ) ||
    x_min >= x_max ||
    y_min >= y_max
  )
})

// Drop all source-specific state when changing modes so an image selected
// for an earlier test cannot silently become part of the next request.
watch(mode, () => {
  address.value = ''
  crop.value = false
  region.value = { ...fullImage }
})

// Emit a separate snapshot on each edit. Copy the crop values before handing
// them to the parent, which may keep them for a pending provider test.
watchEffect(() => {
  const input: DeepSeekToolTestInput = { search_type: mode.value }
  if (needContent.value) input.need_content = true
  if (mode.value === 'image_to_image') {
    if (address.value) input.image_url = address.value
    if (crop.value) input.region = { ...region.value }
  }
  emit('change', input, !invalidUrl.value && !invalidRegion.value)
})
</script>
