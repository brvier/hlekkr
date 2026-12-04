package fr.rvier.hlekkr.ui

import android.os.Environment
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.time.OffsetDateTime
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/** The camera folder (SPEC.md §10). */
private val cameraDir: String
    get() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DCIM), "Camera").path

@Composable
fun FoldersScreen(core: Core, onOpen: (String) -> Unit, onNew: () -> Unit, onAccept: (String) -> Unit) {
    val folders = polled { JSONArray(core.api("GET", "/folders")).objects() }
    val offered = polled(every = 5000) { JSONObject(core.api("GET", "/status")).optJSONArray("offered")?.objects().orEmpty() }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { Text(stringResource(R.string.tab_folders), style = MaterialTheme.typography.headlineSmall) }
        if (folders == null) return@LazyColumn
        items(offered.orEmpty()) { o ->
            Section(stringResource(R.string.offered_folder, o.optString("label").ifEmpty { o.optString("id") })) {
                Button(onClick = { onAccept(o.optString("id")) }) { Text(stringResource(R.string.accept)) }
            }
        }
        if (folders.none { it.optString("path") == cameraDir }) item { CameraSetup(core) }
        items(folders) { f ->
            Section(f.optString("label").ifEmpty { f.optString("id") }, onClick = { onOpen(f.optString("id")) }) {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    val state = if (f.optBoolean("paused")) stringResource(R.string.folder_paused) else label("folder_state_", f.optString("state"))
                    Text("${label("type_", f.optString("type"))} · $state")
                    Text(stringResource(R.string.folder_files, f.optInt("localFiles"), size(f.optLong("localBytes"))))
                    val need = f.optInt("needFiles") + f.optInt("needDeletions")
                    if (need > 0) Text(stringResource(R.string.folder_need, need))
                    if (f.optBoolean("waitingNetwork")) Text(stringResource(R.string.waiting_wifi), color = MaterialTheme.colorScheme.tertiary)
                    val errors = f.optJSONArray("errors")?.length() ?: 0
                    val conflicts = f.optJSONArray("conflicts")?.length() ?: 0
                    if (errors + conflicts > 0) {
                        Text(stringResource(R.string.folder_problems, errors, conflicts), color = MaterialTheme.colorScheme.error)
                    }
                }
            }
        }
        item { OutlinedButton(onClick = onNew) { Text(stringResource(R.string.folder_new)) } }
    }
}

/**
 * Offers to back up the camera folder: send-only; on mobile data, photos
 * go out and files over the size limit (videos) wait for Wi-Fi.
 */
@Composable
private fun CameraSetup(core: Core) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val status = polled { JSONObject(core.api("GET", "/status")) }
    var chosen by remember { mutableStateOf(setOf<String>()) }
    var wifiOnly by remember { mutableStateOf(false) }
    var maxSize by remember { mutableLongStateOf(DEFAULT_MOBILE_MAX) }
    var error by remember { mutableStateOf<String?>(null) }
    Section(stringResource(R.string.camera_title)) {
        Text(stringResource(R.string.camera_text, cameraDir), style = MaterialTheme.typography.bodySmall)
        if (devices.isNullOrEmpty()) {
            Text(stringResource(R.string.camera_no_device))
            return@Section
        }
        devices.forEach { d ->
            val id = d.optString("id")
            Row(verticalAlignment = Alignment.CenterVertically) {
                Checkbox(checked = id in chosen, onCheckedChange = { chosen = if (it) chosen + id else chosen - id })
                Text("${d.optString("name")} (${label("trust_", d.optString("trust"))})")
            }
        }
        NetworkPolicy(wifiOnly, maxSize) { w, m -> wifiOnly = w; maxSize = m }
        Button(enabled = chosen.isNotEmpty() && status != null, onClick = {
            scope.launch {
                runCatching {
                    val me = status!!.optString("deviceId").replace("-", "").take(7).lowercase()
                    core.api("POST", "/folders", JSONObject()
                        .put("id", "photos-$me")
                        .put("label", ctx.getString(R.string.camera_label, status.optString("name")))
                        .put("path", cameraDir)
                        .put("type", "sendonly")
                        .put("network", if (wifiOnly) "wifi-only" else "any")
                        .put("mobileMaxFileSize", if (wifiOnly) 0 else maxSize)
                        .put("devices", JSONArray(chosen.toList())))
                    withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                }.onFailure { error = it.message }
            }
        }) { Text(stringResource(R.string.camera_start)) }
        ErrorText(error)
    }
}

/** A short local date and time for an RFC 3339 time from the core. */
private fun date(iso: String): String =
    runCatching {
        OffsetDateTime.parse(iso).atZoneSameInstant(java.time.ZoneId.systemDefault())
            .format(DateTimeFormatter.ofLocalizedDateTime(FormatStyle.SHORT))
    }.getOrDefault(iso)

@Composable
fun FolderScreen(core: Core, id: String, onBack: () -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var error by remember { mutableStateOf<String?>(null) }
    var notice by remember { mutableStateOf<String?>(null) }
    var removing by remember(id) { mutableStateOf(false) }
    var limit by remember(id) { mutableIntStateOf(100) }
    // Bumped after an action, to read the folder again at once.
    var tick by remember(id) { mutableIntStateOf(0) }
    val f = polled(id, tick) { JSONObject(core.api("GET", "/folders/$id")) }
    val backup = polled(id, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/backup")) }.getOrNull() }
    val page = polled(id, limit, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/files?limit=$limit")) }.getOrNull() }
    val conflicts = polled(id, tick, every = 5000) { JSONArray(core.api("GET", "/folders/$id/conflicts")).objects() }
    fun act(block: suspend () -> Unit) {
        scope.launch {
            error = null
            runCatching { block() }.onFailure { error = it.message }
            tick++
        }
    }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        item { OutlinedButton(onClick = onBack) { Text(stringResource(R.string.back)) } }
        if (f == null) return@LazyColumn
        val paused = f.optBoolean("paused")
        item {
            Section(f.optString("label").ifEmpty { id }) {
                Text(f.optString("path"), style = MaterialTheme.typography.bodySmall)
                val state = if (paused) stringResource(R.string.folder_paused) else label("folder_state_", f.optString("state"))
                Text("${label("type_", f.optString("type"))} · $state")
                val local = f.optInt("receiveOnlyChanges")
                if (local > 0) Text(stringResource(R.string.folder_local_changes, local), style = MaterialTheme.typography.bodySmall)
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedButton(onClick = { act { core.api("POST", "/folders/$id/rescan") } }) { Text(stringResource(R.string.rescan)) }
                    OutlinedButton(onClick = {
                        act {
                            core.api("POST", "/folders/$id/" + if (paused) "resume" else "pause")
                            withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                        }
                    }) { Text(stringResource(if (paused) R.string.folder_resume else R.string.folder_pause)) }
                }
                ErrorText(error)
            }
        }
        item {
            Section(stringResource(R.string.network_title)) {
                if (f.optBoolean("waitingNetwork")) Text(stringResource(R.string.waiting_wifi), color = MaterialTheme.colorScheme.tertiary)
                val held = f.optInt("heldFiles")
                val inForce = f.optLong("sizeLimit")
                if (held > 0) {
                    Text(
                        if (inForce > 0) stringResource(R.string.held_files, held, size(inForce))
                        else stringResource(R.string.held_files_peer, held),
                        color = MaterialTheme.colorScheme.tertiary,
                    )
                }
                NetworkPolicy(f.optString("network") == "wifi-only", f.optLong("mobileMaxFileSize")) { w, m ->
                    act {
                        core.api("POST", "/folders/$id/network", JSONObject()
                            .put("network", if (w) "wifi-only" else "any").put("mobileMaxFileSize", m))
                        withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                    }
                }
            }
        }
        val deletions = f.optInt("pendingDeletions")
        if (deletions > 0) {
            item {
                Section(label("problem_", "mass-deletion")) {
                    Text(stringResource(R.string.folder_deletions, deletions))
                    Button(onClick = { act { core.api("POST", "/folders/$id/confirm-deletions") } }) {
                        Text(stringResource(R.string.folder_deletions_confirm))
                    }
                }
            }
        }
        if (!conflicts.isNullOrEmpty()) {
            item { Text(stringResource(R.string.conflicts_title), style = MaterialTheme.typography.titleMedium) }
            items(conflicts) { c -> ConflictCard(c) { keep -> act {
                val r = JSONObject(core.api("POST", "/conflicts/resolve", JSONObject()
                    .put("folder", id).put("name", c.optString("name")).put("keep", keep)))
                notice = ctx.getString(R.string.kept, r.optString("kept"))
            } } }
        }
        notice?.let { item { Text(it, style = MaterialTheme.typography.bodySmall) } }
        val errors = f.optJSONArray("errors")?.objects().orEmpty()
        if (errors.isNotEmpty()) {
            item {
                Section(stringResource(R.string.errors_title)) {
                    errors.forEach { e ->
                        Text(e.optString("name"), style = MaterialTheme.typography.bodyMedium)
                        Text("${e.optString("message")} (${ago(e.optString("time")) ?: ""})",
                            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                    }
                }
            }
        }
        if (backup != null) {
            item {
                Section(stringResource(R.string.backup_title)) {
                    Text(stringResource(R.string.backup_files, backup.optInt("files"), size(backup.optLong("bytes"))))
                    Text(stringResource(R.string.backup_trusted, backup.optInt("onTrusted")))
                    Text(stringResource(R.string.backup_nodes_only, backup.optInt("onNodesOnly")))
                    val nowhere = backup.optInt("nowhere")
                    Text(stringResource(R.string.backup_nowhere, nowhere, size(backup.optLong("nowhereBytes"))),
                        color = if (nowhere > 0) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurface)
                }
            }
        }
        val files = page?.optJSONArray("files")?.objects().orEmpty()
        items(files) { file -> FileRow(file) }
        if (page?.optString("next").orEmpty().isNotEmpty() && limit < 1000) {
            item { OutlinedButton(onClick = { limit += 100 }) { Text(stringResource(R.string.more)) } }
        }
        item {
            // Two steps: the folder stops syncing, its files stay.
            if (!removing) {
                TextButton(onClick = { removing = true }) { Text(stringResource(R.string.folder_remove)) }
            } else {
                Button(onClick = {
                    scope.launch {
                        runCatching {
                            core.api("DELETE", "/folders/$id")
                            withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                        }.onSuccess { onBack() }.onFailure { error = it.message; removing = false }
                    }
                }) { Text(stringResource(R.string.folder_remove_confirm)) }
            }
        }
    }
}

/** A conflict copy and the file it conflicts with, and the three choices. */
@Composable
private fun ConflictCard(c: JSONObject, onKeep: (String) -> Unit) {
    val unknown = stringResource(R.string.unknown_device)
    Section(c.optString("original")) {
        Text(stringResource(R.string.conflict_text, c.optString("original")), style = MaterialTheme.typography.bodySmall)
        if (c.optBoolean("originalExists")) {
            Text(stringResource(R.string.conflict_original, size(c.optLong("originalSize")),
                date(c.optString("originalModified")), c.optString("originalBy").ifEmpty { unknown }))
        } else {
            Text(stringResource(R.string.conflict_original_gone))
        }
        Text(stringResource(R.string.conflict_copy, size(c.optLong("size")), date(c.optString("modified")),
            c.optString("by").ifEmpty { unknown }))
        Text(c.optString("name"), style = MaterialTheme.typography.bodySmall)
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OutlinedButton(onClick = { onKeep("original") }) { Text(stringResource(R.string.keep_original)) }
            OutlinedButton(onClick = { onKeep("conflict") }) { Text(stringResource(R.string.keep_conflict)) }
        }
        OutlinedButton(onClick = { onKeep("both") }) { Text(stringResource(R.string.keep_both)) }
    }
}

/** A file with « sauvegardée sur N appareils », untrusted nodes apart (SPEC.md §10). */
@Composable
private fun FileRow(file: JSONObject) {
    val trusted = file.optJSONArray("trusted")?.length() ?: 0
    val nodes = file.optJSONArray("untrusted")?.length() ?: 0
    val total = trusted + nodes
    Column {
        Text(file.optString("name"), style = MaterialTheme.typography.bodyMedium)
        val text = when {
            total == 0 -> stringResource(R.string.saved_nowhere)
            nodes == 0 -> pluralStringResource(R.plurals.saved_on, total, total)
            else -> pluralStringResource(R.plurals.saved_on, total, total) + " " +
                pluralStringResource(R.plurals.saved_nodes, nodes, nodes)
        }
        Text(text, style = MaterialTheme.typography.bodySmall,
            color = if (total == 0) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant)
        HorizontalDivider()
    }
}
