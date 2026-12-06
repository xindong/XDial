package com.xd.xdial.android;

import android.content.Context;
import android.content.pm.PackageInfo;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import org.json.JSONObject;

final class CompanyPresetInstaller {
 private static final String ASSET="company-seed.json";
 private CompanyPresetInstaller(){}

 static String initialProfile(Context context)throws Exception{
  PackageInfo install=context.getPackageManager().getPackageInfo(context.getPackageName(),0);
  if(install.firstInstallTime!=install.lastUpdateTime)return "";
  return bundledProfile(context);
 }
 static String bundledProfile(Context context)throws Exception{
  String[] assets=context.getAssets().list("");
  if(assets==null)throw new IOException("Cannot list app assets");
  if(!Arrays.asList(assets).contains(ASSET))return "";
  try(InputStream input=context.getAssets().open(ASSET);ByteArrayOutputStream bytes=new ByteArrayOutputStream()){
   byte[] buffer=new byte[8192];int count;
   while((count=input.read(buffer))!=-1){
    if(bytes.size()+count>2*1024*1024)throw new IOException("Preset too large");
    bytes.write(buffer,0,count);
   }
   JSONObject seed=new JSONObject(new String(bytes.toByteArray(),StandardCharsets.UTF_8));
   JSONObject profile=seed.getJSONObject("profile");
   if(!"xdial-mobile-seed".equals(seed.getString("format"))||profile.getJSONArray("scenarios").length()!=4)throw new IOException("Invalid company preset");
   if(seed.has("region_scenarios"))profile.put("region_scenarios",seed.getJSONObject("region_scenarios"));
   return profile.toString();
  }
 }
}
