package com.smush.core

import okhttp3.OkHttpClient
import okhttp3.Request

class ApiClient {
    val client: OkHttpClient = OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build()
    fun execute(request: Request) = client.newCall(request.also { require(it.url.isHttps) { "HTTPS required" } }).execute()
}
