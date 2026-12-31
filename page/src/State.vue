<!-- A state as a chip with icon and word, with what it means on hover, focus and tap. -->
<!-- Tab closes the tooltip first: closed by losing focus, Vuetify would take focus back. -->
<template>
  <button ref="button" type="button" class="state" :class="entry.colour" :aria-label="`${text || entry.label}. ${entry.tip}`" @click.stop="open = true"
    @focus="byKeyboard" @blur="open = false" @keydown.tab="open = false" @keydown.esc="open = false" @pointerenter="hover(true, $event)" @pointerleave="hover(false, $event)">
    <v-icon class="mark" :icon="entry.icon" size="18" />
    <span>{{ text || entry.label }}</span>
    <v-tooltip v-model="open" eager activator="parent" :open-on-hover="false" :open-on-focus="false" :open-on-click="false"
      :text="entry.tip" :aria-label="entry.tip" location="top" max-width="300" />
  </button>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue';

// kind is one of the tables of view.js, ex. METHODS.
const props = defineProps({ kind: { type: Object, required: true }, state: { type: String, required: true }, text: { type: String, default: '' } });
const entry = computed(() => props.kind[props.state] || { label: props.state, icon: 'mdi-help', colour: 'grey', tip: props.state });
const open = ref(false);
const button = ref(null);
const byKeyboard = (event) => { if (event.target.matches(':focus-visible')) open.value = true; };
const hover = (to, event) => { if (event.pointerType !== 'touch') open.value = to; };
// A tapped button gets no focus in every browser, so no blur would close it.
const outside = (event) => { if (!button.value.contains(event.target)) open.value = false; };
const listen = (on) => document[on ? 'addEventListener' : 'removeEventListener']('pointerdown', outside, true);
watch(open, listen);
onBeforeUnmount(() => listen(false));
</script>

<style scoped>
/* MOS's own style sheet or none: nothing of the browser's button is left. */
.state {
  appearance: none; border: 0; margin: 0; font: inherit; font-size: 0.8125rem;
  display: inline-flex; align-items: center; gap: 4px; min-height: 24px; padding: 2px 10px 2px 8px; border-radius: 999px;
  line-height: 1.3; text-align: left; cursor: help;
  color: rgb(var(--v-theme-on-surface));
  background: color-mix(in srgb, var(--tone) 14%, transparent);
}
.state:focus-visible { outline: 2px solid rgb(var(--v-theme-primary)); outline-offset: 1px; }
/* The theme's colour, moved towards the text colour so the icon stands out in both themes. */
.mark { color: color-mix(in srgb, var(--tone) 65%, rgb(var(--v-theme-on-surface))); }
.error { --tone: rgb(var(--v-theme-error)); }
.warning { --tone: rgb(var(--v-theme-warning)); }
.info { --tone: rgb(var(--v-theme-info)); }
.success { --tone: rgb(var(--v-theme-success)); }
.grey { --tone: rgb(var(--v-theme-on-surface)); }
/* Vuetify's own classes of the same names would colour the whole chip. */
.state.error, .state.warning, .state.info, .state.success, .state.grey { background-color: color-mix(in srgb, var(--tone) 14%, transparent) !important; color: rgb(var(--v-theme-on-surface)) !important; }
</style>
