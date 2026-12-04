plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
}

// The project's name is written in core/brand only (CLAUDE.md): the app's
// label and URL scheme are read from there.
val brandSource = rootDir.resolve("../core/brand/brand.go").readText()
fun brandConst(name: String): String =
    Regex("""(?m)\b$name\s*=\s*"([^"]+)"""").find(brandSource)?.groupValues?.get(1)
        ?: error("core/brand/brand.go: constant $name not found")

android {
    namespace = "fr.rvier.hlekkr"
    compileSdk {
        version = release(37) { minorApiLevel = 2 }
    }

    defaultConfig {
        applicationId = "fr.rvier.hlekkr"
        minSdk = 30
        targetSdk = 36
        versionCode = 5
        versionName = "0.5.0"
        manifestPlaceholders["urlScheme"] = brandConst("Name")
        resValue("string", "app_name", brandConst("DisplayName"))
    }

    buildTypes {
        release {
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        compose = true
        resValues = true
    }
}

dependencies {
    // Go core bound by gomobile (`make android-aar` writes app/libs/hlekkr.aar).
    implementation(files("libs/hlekkr.aar"))

    implementation(platform("androidx.compose:compose-bom:2026.12.00"))
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.11.1")
    // Background synchronization: MediaStore trigger, network constraints.
    implementation("androidx.work:work-runtime-ktx:2.12.0")
    // QR code scanning without Google services (SPEC.md §10).
    implementation("androidx.camera:camera-camera2:1.7.0")
    implementation("androidx.camera:camera-lifecycle:1.7.0")
    implementation("androidx.camera:camera-view:1.7.0")
    implementation("com.google.zxing:core:3.5.4")
}
