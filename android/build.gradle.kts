plugins {
    id("com.android.application") version "9.5.3" apply false
    // AGP 9 compiles Kotlin itself; declaring KGP here only pins its version so
    // that it matches the Compose compiler plugin below.
    id("org.jetbrains.kotlin.android") version "2.5.0" apply false
    id("org.jetbrains.kotlin.plugin.compose") version "2.5.0" apply false
}
