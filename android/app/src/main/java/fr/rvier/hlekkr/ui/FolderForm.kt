package fr.rvier.hlekkr.ui

import android.os.Environment
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.core.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.nio.file.Files
import java.text.Normalizer
import kotlin.random.Random

/** Where a folder goes by default: at the root of the shared storage, under a name it accepts. */
private fun defaultPath(label: String): String =
    File(Environment.getExternalStorageDirectory(), Mobile.storageName(label.trim()).ifEmpty { "Dossier" }).path

/** A folder ID from its name (config.ValidFolderID), unique enough to share. */
private fun newID(label: String): String {
    val ascii = Normalizer.normalize(label, Normalizer.Form.NFD).replace(Regex("\\p{M}"), "")
    val slug = ascii.lowercase().replace(Regex("[^a-z0-9]+"), "-").trim('-').take(40).ifEmpty { "dossier" }
    val tail = (1..5).map { "abcdefghijklmnopqrstuvwxyz0123456789"[Random.nextInt(36)] }.joinToString("")
    return "$slug-$tail"
}

/** Whether a directory holds anything; its first entry is enough to know. */
private fun hasFiles(dir: File): Boolean =
    runCatching { Files.newDirectoryStream(dir.toPath()).use { it.iterator().hasNext() } }.getOrDefault(false)

/**
 * Accepts a folder offered by another device (its ID is in the route) or
 * creates a new one to share. Accepting is one step: the place and the
 * options have sensible defaults, shown in words and changed only if wanted.
 */
@Composable
fun FolderForm(core: Core, screen: Screen, nav: Nav) {
    val offered = screen.arg.ifEmpty { null }
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val status = polled(every = 5000) { JSONObject(core.api("GET", "/status")) }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    val allFiles = polled(every = 1500) { Environment.isExternalStorageManager() }
    // An ignored folder can still be accepted (D45): it is found among those set aside.
    val proposed = status?.optJSONArray("offered")?.objects()?.firstOrNull { it.optString("id") == offered }
    val offer = proposed ?: status?.optJSONArray("ignored")?.objects()?.firstOrNull { it.optString("id") == offered }
    // On an untrusted node, it is a vault that was removed: it is taken back as
    // it was, and has no place to choose.
    val vault = offered != null && status?.optBoolean("untrusted") == true
    var ignoring by rememberSaveable { mutableStateOf(false) }
    var label by rememberSaveable { mutableStateOf("") }
    var path by rememberSaveable { mutableStateOf("") }
    var browsing by rememberSaveable { mutableStateOf(false) }
    var options by rememberSaveable { mutableStateOf(false) }
    var type by rememberSaveable { mutableStateOf("sendreceive") }
    var chosen by rememberSaveable { mutableStateOf(setOf<String>()) }
    var wifiOnly by rememberSaveable { mutableStateOf(false) }
    var maxSize by rememberSaveable { mutableLongStateOf(DEFAULT_MOBILE_MAX) }
    LaunchedEffect(offer != null) {
        if (offer != null && path.isEmpty()) path = defaultPath(offer.optString("label").ifEmpty { offer.optString("id") })
    }
    val filled = polled(path, every = 5000) { withContext(Dispatchers.IO) { hasFiles(File(path)) } }
    val name = offer?.optString("label")?.ifEmpty { offered } ?: offered.orEmpty()
    if (browsing) {
        FolderPicker(path, if (offered != null) name else label, onPick = { path = it; browsing = false }, onDismiss = { browsing = false })
        return
    }
    Page(
        when {
            vault -> stringResource(R.string.vault_again_title, name)
            offered != null -> stringResource(R.string.folder_accept_title, name)
            else -> stringResource(R.string.folder_new)
        },
        onBack = nav::back,
    ) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            if (offered != null) {
                if (offer == null) {
                    // Accepted meanwhile, or withdrawn; or not read yet, or
                    // being accepted right now.
                    if (status != null && !screen.busy) Group { Note(stringResource(R.string.offer_gone)) }
                    return@Column
                }
                if (vault) {
                    Text(stringResource(R.string.vault_again_text), style = MaterialTheme.typography.bodyLarge)
                    ErrorText(screen.error)
                    Button(enabled = !screen.busy, modifier = Modifier.fillMaxWidth(), onClick = {
                        chrome.submit(then = { nav.replace(screen, "folder/$offered") }) {
                            core.api("POST", "/folders", JSONObject().put("id", offered).put("type", "vault"))
                        }
                    }) { Text(stringResource(R.string.vault_again)) }
                    return@Column
                }
                val by = devices?.firstOrNull { it.optString("id") == offer.optString("device") }
                Text(stringResource(R.string.folder_accept_text, deviceName(by, offer.optString("device"))),
                    style = MaterialTheme.typography.bodyLarge)
            } else {
                OutlinedTextField(label, {
                    if (path.isEmpty() || path == defaultPath(label)) path = defaultPath(it)
                    label = it
                }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.folder_label)) }, singleLine = true)
            }
            Group(stringResource(R.string.folder_path)) {
                Item(
                    if (path.isEmpty()) "…" else prettyPath(path),
                    null,
                    icon = { Badge(Glyphs.Folder, Tone.IDLE) },
                    onClick = { browsing = true },
                    trailing = { TextButton(onClick = { browsing = true }) { Text(stringResource(R.string.change)) } },
                )
                if (filled == true && type != "receiveonly") Note(stringResource(R.string.folder_filled), Tone.ATTENTION.color())
            }
            // Anywhere but in the app's own directory, on an SD card too.
            val closed = allFiles != true && !File(path.trim()).startsWith(ctx.dataDir)
            if (closed) Permissions(compact = true, only = setOf("files"))
            if (offered == null) {
                Group(stringResource(R.string.folder_devices)) {
                    if (devices.isNullOrEmpty()) Note(stringResource(R.string.camera_no_device))
                    devices.orEmpty().forEach { d ->
                        val id = d.optString("id")
                        val on = id in chosen
                        Item(
                            deviceName(d),
                            label("trust_", d.optString("trust")),
                            onClick = { chosen = if (on) chosen - id else chosen + id },
                            trailing = { Checkbox(checked = on, onCheckedChange = null) },
                        )
                    }
                }
            }
            if (!options) {
                Group {
                    Item(
                        stringResource(R.string.options),
                        label("type_", type).replaceFirstChar { it.uppercase() } + " · " + networkSummary(wifiOnly, maxSize),
                        onClick = { options = true },
                    )
                }
            } else {
                Group(stringResource(R.string.folder_type)) {
                    Column(Modifier.padding(horizontal = 8.dp)) {
                        Choices(listOf(
                            "sendreceive" to stringResource(R.string.folder_type_sendreceive),
                            "receiveonly" to stringResource(R.string.folder_type_receiveonly),
                            "sendonly" to stringResource(R.string.folder_type_sendonly),
                        ), type) { type = it }
                    }
                }
                Group { NetworkPolicyItem(wifiOnly, maxSize) { w, m -> wifiOnly = w; maxSize = m } }
            }
            ErrorText(screen.error)
            val ready = !screen.busy && path.isNotBlank() && !closed &&
                (offered != null || (label.isNotBlank() && chosen.isNotEmpty()))
            Button(enabled = ready, modifier = Modifier.fillMaxWidth(), onClick = {
                chrome.submit(then = { nav.replace(screen, "folder/$it") }) {
                    val id = offered ?: newID(label)
                    val body = JSONObject().put("id", id).put("path", path.trim()).put("type", type)
                        .put("network", if (wifiOnly) "wifi-only" else "any")
                        .put("mobileMaxFileSize", if (wifiOnly) 0 else maxSize)
                    if (offered == null) body.put("label", label.trim()).put("devices", JSONArray(chosen.toList()))
                    core.api("POST", "/folders", body)
                    id
                }
            }) { Text(stringResource(if (offered != null) R.string.accept else R.string.folder_create)) }
            if (proposed != null) {
                TextButton(onClick = { ignoring = true }, modifier = Modifier.fillMaxWidth()) {
                    Text(stringResource(R.string.offer_ignore))
                }
            }
        }
    }
    if (ignoring && offered != null) {
        ConfirmDialog(
            stringResource(R.string.offer_ignore_title, name),
            stringResource(R.string.offer_ignore_text),
            stringResource(R.string.offer_ignore_confirm),
            onConfirm = {
                chrome.act(said = { chrome.text(R.string.offer_ignored, name) }, then = { nav.leave(screen) }) {
                    core.api("POST", "/offered/$offered/ignore")
                }
            },
            onDismiss = { ignoring = false },
        )
    }
}
