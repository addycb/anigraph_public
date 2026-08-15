<template>
  <v-app>
    <AppBar clickable-title />

    <v-main>
      <v-container class="error-container">
        <v-icon size="64" color="error">mdi-map-marker-question</v-icon>
        <h1 class="text-h5 mt-4">Page not found</h1>
        <p class="text-body-1 text-medium-emphasis mt-2">
          The page you're looking for doesn't exist or has been moved.
        </p>
        <v-btn color="primary" class="mt-6" to="/"> Return Home </v-btn>
      </v-container>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
document.title = 'Page Not Found - Anigraph';
</script>

<style scoped>
.error-container {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  min-height: 60vh;
}
</style>
