package fr.rvier.hlekkr.ui

import android.os.Environment
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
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
import androidx.work.ExistingWorkPolicy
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

/** The camera folder (SPEC.md §10). */
private val cameraDir: String
    get() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DCIM), "Camera").path

@Composable
fun FoldersScreen(core: Core, onOpen: (String) -> Unit) {
    val folders = polled { JSONArray(core.api("GET", "/folders")).objects() }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { Text(stringResource(R.string.tab_folders), style = MaterialTheme.typography.headlineSmall) }
        if (folders == null) return@LazyColumn
        if (folders.none { it.optString("path") == cameraDir }) item { CameraSetup(core) }
        items(folders) { f ->
            Section(f.optString("label").ifEmpty { f.optString("id") }, onClick = { onOpen(f.optString("id")) }) {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text("${label("type_", f.optString("type"))} · ${label("folder_state_", f.optString("state"))}")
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
    }
}

/** Offers to back up the camera folder: send-only, Wi-Fi only by default. */
@Composable
private fun CameraSetup(core: Core) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val status = polled { JSONObject(core.api("GET", "/status")) }
    var chosen by remember { mutableStateOf(setOf<String>()) }
    var wifiOnly by remember { mutableStateOf(true) }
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
        Row(verticalAlignment = Alignment.CenterVertically) {
            Switch(checked = wifiOnly, onCheckedChange = { wifiOnly = it })
            Text("  " + stringResource(R.string.wifi_only))
        }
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
                        .put("devices", JSONArray(chosen.toList())))
                    withContext(Dispatchers.IO) { Scheduler.armMedia(ctx, core, ExistingWorkPolicy.REPLACE) }
                }.onFailure { error = it.message }
            }
        }) { Text(stringResource(R.string.camera_start)) }
        ErrorText(error)
    }
}

@Composable
fun FolderScreen(core: Core, id: String, onBack: () -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var error by remember { mutableStateOf<String?>(null) }
    var limit by remember(id) { mutableIntStateOf(100) }
    val f = polled(id) { JSONObject(core.api("GET", "/folders/$id")) }
    val backup = polled(id, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/backup")) }.getOrNull() }
    val page = polled(id, limit, every = 5000) { runCatching { JSONObject(core.api("GET", "/folders/$id/files?limit=$limit")) }.getOrNull() }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        item {
            OutlinedButton(onClick = onBack) { Text(stringResource(R.string.back)) }
        }
        if (f == null) return@LazyColumn
        item {
            Section(f.optString("label").ifEmpty { id }) {
                Text(f.optString("path"), style = MaterialTheme.typography.bodySmall)
                Text("${label("type_", f.optString("type"))} · ${label("folder_state_", f.optString("state"))}")
                if (f.optBoolean("waitingNetwork")) Text(stringResource(R.string.waiting_wifi), color = MaterialTheme.colorScheme.tertiary)
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Switch(checked = f.optString("network") == "wifi-only", onCheckedChange = { on ->
                        scope.launch {
                            runCatching {
                                core.api("POST", "/folders/$id/network", JSONObject().put("network", if (on) "wifi-only" else "any"))
                                withContext(Dispatchers.IO) { Scheduler.armMedia(ctx, core, ExistingWorkPolicy.REPLACE) }
                            }.onFailure { error = it.message }
                        }
                    })
                    Text("  " + stringResource(R.string.wifi_only))
                }
                OutlinedButton(onClick = {
                    scope.launch { runCatching { core.api("POST", "/folders/$id/rescan") }.onFailure { error = it.message } }
                }) { Text(stringResource(R.string.rescan)) }
                ErrorText(error)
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
