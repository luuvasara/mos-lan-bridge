<!-- One setting as a row: what it is, the control, and why. -->
<template>
  <div class="field" :class="{ stacked }">
    <label class="name" :for="id">{{ label }}</label>
    <div class="control"><slot :note="`${id}-note`" /></div>
    <p :id="`${id}-note`" class="note text-medium-emphasis">{{ note }}</p>
  </div>
</template>

<script setup>
defineProps({ id: { type: String, required: true }, label: { type: String, required: true }, note: { type: String, required: true },
  // In a dialog there is no room for three columns.
  stacked: { type: Boolean, default: false } });
</script>

<style scoped>
.field {
  display: grid;
  grid-template-columns: minmax(0, 12rem) minmax(0, 20rem) minmax(0, 1fr);
  gap: 4px 16px;
  align-items: center;
  padding: 8px 0;
  border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity));
}
.field.stacked { grid-template-columns: minmax(0, 1fr); }
.name { font-weight: 500; overflow-wrap: anywhere; }
.control { min-width: 0; }
.note { font-size: 0.8125rem; line-height: 1.45; overflow-wrap: anywhere; }
@media (max-width: 960px) {
  .field { grid-template-columns: minmax(0, 1fr); }
}
</style>
