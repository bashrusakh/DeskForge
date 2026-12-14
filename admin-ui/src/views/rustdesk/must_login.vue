<template>
  <runtime-toggle :can-send="canSend" command="ml" name="MUST_LOGIN"/>
</template>

<script setup>
  import RuntimeToggle from './RuntimeToggle.vue'

  defineProps({ canSend: Boolean })
</script>
