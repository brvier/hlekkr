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
        versionCode = 14
        versionName = "0.13.0"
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

// Third-party notices, shown in Settings > Licenses (docs/DECISIONS.md D15):
// this project's license, the Go modules' (NOTICES, `make notices`) and those
// of the Android libraries packaged in the APK, as Gradle resolves them.
//
// Licenses of the Android libraries, checked against their Maven POM files:
// the first prefix of "group:name" that matches applies. A library matching
// none fails the build: check its license, then add it here. Each text is in
// app/notices/<key>.txt, copied from the libraries.
val noticeRules = listOf(
    // CameraX includes code from libyuv (camera-core's POM).
    "androidx.camera:camera-core:" to "apache-2.0 libyuv",
    "androidx." to "apache-2.0",
    "org.jetbrains" to "apache-2.0", // Kotlin, kotlinx, JetBrains annotations
    "com.google.zxing:" to "apache-2.0",
    "com.google.guava:" to "apache-2.0",
    "com.google.errorprone:" to "apache-2.0",
    "com.google.j2objc:" to "apache-2.0",
    "com.google.code.findbugs:" to "apache-2.0",
    "com.google.dagger:" to "apache-2.0",
    "com.google.auto.value:" to "apache-2.0",
    "javax.inject:" to "apache-2.0",
    "org.jspecify:" to "apache-2.0",
    "jakarta.inject:" to "apache-2.0 jakarta-inject-notice",
    "org.checkerframework:" to "checker-qual-mit",
)
val noticeTitles = mapOf(
    "apache-2.0" to "Licence Apache 2.0",
    "libyuv" to "libyuv, licence BSD 3 clauses",
    "jakarta-inject-notice" to "Avis (NOTICE) de Jakarta Dependency Injection",
    "checker-qual-mit" to "Checker Framework, licence MIT",
)

abstract class Notices : DefaultTask() {
    /** The libraries in the APK, as "group:name:version". */
    @get:Input abstract val components: ListProperty<String>
    /** noticeRules, as "prefix key…". */
    @get:Input abstract val rules: ListProperty<String>
    @get:Input abstract val titles: MapProperty<String, String>
    @get:InputFile @get:PathSensitive(PathSensitivity.NONE) abstract val license: RegularFileProperty
    @get:InputFile @get:PathSensitive(PathSensitivity.NONE) abstract val goNotices: RegularFileProperty
    @get:InputDirectory @get:PathSensitive(PathSensitivity.RELATIVE) abstract val texts: DirectoryProperty
    @get:OutputDirectory abstract val outputDir: DirectoryProperty

    @TaskAction
    fun write() {
        val rules = rules.get().map { it.substringBefore(' ') to it.substringAfter(' ').split(' ') }
        val titles = titles.get()
        val byKey = titles.keys.associateWith { mutableListOf<String>() }
        val unknown = mutableListOf<String>()
        for (c in components.get()) {
            val keys = rules.firstOrNull { c.startsWith(it.first) }?.second
            if (keys == null) unknown += c else keys.forEach { byKey.getValue(it) += c }
        }
        if (unknown.isNotEmpty()) {
            throw GradleException("license unknown for ${unknown.joinToString()}: check it, then add it to noticeRules in app/build.gradle.kts")
        }
        val out = StringBuilder()
        out.append(license.get().asFile.readText().trim()).append("\n\n\n")
        out.append(goNotices.get().asFile.readText().trim()).append("\n\n\n")
        out.append("Bibliothèques Android\n=====================\n\n")
        out.append("Bibliothèques de l'application Android, chacune sous sa propre licence,\ndont le texte suit.\n")
        for ((key, comps) in byKey) {
            if (comps.isEmpty()) continue
            out.append("\n== ").append(titles.getValue(key)).append('\n')
            comps.forEach { out.append("-- ").append(it).append('\n') }
            out.append('\n').append(texts.file("$key.txt").get().asFile.readText().trim()).append('\n')
        }
        outputDir.get().asFile.resolve("licenses.txt").writeText(out.toString())
    }
}

androidComponents {
    onVariants { variant ->
        val notices = tasks.register<Notices>("${variant.name}Notices") {
            components.set(variant.runtimeConfiguration.incoming.resolutionResult.rootComponent.map { root ->
                val found = sortedSetOf<String>()
                fun walk(c: ResolvedComponentResult) {
                    for (d in c.dependencies) {
                        val s = (d as? ResolvedDependencyResult)?.selected ?: continue
                        val id = s.id as? ModuleComponentIdentifier ?: continue
                        // A BOM only sets versions: it puts nothing in the APK.
                        if (id.module.endsWith("-bom")) continue
                        if (found.add("${id.group}:${id.module}:${id.version}")) walk(s)
                    }
                }
                walk(root)
                found.toList()
            })
            rules.set(noticeRules.map { "${it.first} ${it.second}" })
            titles.set(noticeTitles)
            license.set(layout.projectDirectory.file("../../LICENSE"))
            goNotices.set(layout.projectDirectory.file("../../NOTICES"))
            texts.set(layout.projectDirectory.dir("notices"))
        }
        variant.sources.assets?.addGeneratedSourceDirectory(notices, Notices::outputDir)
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
    // Already brought by the libraries above: declared because the app calls it.
    implementation("androidx.core:core-ktx:1.19.1")
    // Background synchronization: MediaStore trigger, network constraints.
    implementation("androidx.work:work-runtime-ktx:2.12.0")
    // QR code scanning without Google services (SPEC.md §10).
    implementation("androidx.camera:camera-camera2:1.7.0")
    implementation("androidx.camera:camera-lifecycle:1.7.0")
    implementation("androidx.camera:camera-view:1.7.0")
    implementation("com.google.zxing:core:3.5.4")
}
