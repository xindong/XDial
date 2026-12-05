package com.xd.xdial.android;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Iterator;
import java.util.Locale;
import org.json.JSONArray;
import org.json.JSONObject;
import libbox.Libbox;

final class CompanyPreset {
 static final String NAME="公司测试预置";
 final JSONObject profile,regions;

 CompanyPreset(File file)throws Exception{
  if(!file.isFile()||file.length()>2*1024*1024)throw new IOException("Preset unavailable");
  byte[] bytes=Files.readAllBytes(file.toPath());
  if(bytes.length>2*1024*1024)throw new IOException("Preset too large");
  JSONObject root=new JSONObject(new String(bytes,StandardCharsets.UTF_8));
  profile=root.has("profile")?root.getJSONObject("profile"):root;
  JSONObject metadata=root.has("region_scenarios")?root:profile;
  regions=metadata.has("region_scenarios")?metadata.getJSONObject("region_scenarios"):new JSONObject();
 }

 String apply(String library,String sourceID)throws Exception{
  JSONObject snapshot=new JSONObject(library),owners=snapshot.getJSONObject("scenarioSources");
  JSONArray records=snapshot.getJSONArray("profiles"),baseline=null;
  for(int index=0;index<records.length();index++){
   JSONObject record=records.getJSONObject(index);
   if(sourceID.equals(record.getString("id"))&&record.isNull("source"))baseline=record.getJSONObject("baseline").getJSONArray("scenarios");
  }
  if(baseline==null)throw new IOException("Preset source unavailable");
  JSONArray original=profile.getJSONArray("scenarios"),mapped=new JSONObject(Libbox.cloneProfile(profile.toString(),sourceID)).getJSONArray("scenarios");
  if(original.length()!=mapped.length())throw new IOException("Preset scenarios changed");
  HashMap<String,String> ids=new HashMap<>(),names=new HashMap<>();
  for(int index=0;index<original.length();index++){
   JSONObject scene=original.getJSONObject(index),clone=mapped.getJSONObject(index);
   String id=clone.getString("id"),name=scene.getString("name");
   if(!name.equals(clone.getString("name"))||ids.put(scene.getString("id"),id)!=null)throw new IOException("Ambiguous preset scenario");
   names.put(id,name);
  }
  HashMap<String,String> oldNames=new HashMap<>();
  for(int index=0;index<baseline.length();index++){
   JSONObject scene=baseline.getJSONObject(index);String id=scene.getString("id"),name=scene.getString("name");
   if(names.containsKey(id))oldNames.put(id,baseline.length()==1?NAME:NAME+" · "+name);
  }
  JSONObject runtime=new JSONObject(Libbox.profileLibraryRuntime(library));JSONArray scenes=runtime.getJSONArray("scenarios");
  HashSet<String> live=new HashSet<>();boolean changed=false;
  for(int index=0;index<scenes.length();index++){
   JSONObject scene=scenes.getJSONObject(index);String id=scene.getString("id");
   if(!sourceID.equals(owners.optString(id))||!oldNames.containsKey(id))continue;
   live.add(id);
   if(oldNames.get(id).equals(scene.getString("name"))&&!names.get(id).equals(scene.getString("name"))){scene.put("name",names.get(id));changed=true;}
  }
  JSONObject current=runtime.isNull("region_scenarios")?new JSONObject():runtime.getJSONObject("region_scenarios");
  HashSet<String> occupied=new HashSet<>();
  for(Iterator<String> keys=current.keys();keys.hasNext();)occupied.add(keys.next().trim().toUpperCase(Locale.ROOT));
  HashSet<String> seen=new HashSet<>();JSONObject presetRegions=new JSONObject();
  for(Iterator<String> keys=regions.keys();keys.hasNext();){
   String raw=keys.next(),region=raw.trim().toUpperCase(Locale.ROOT),target=ids.get(regions.getString(raw));
   if(!(region.equals("*")||region.matches("[A-Z]{2}"))||target==null||!seen.add(region))throw new IOException("Invalid preset region");
   presetRegions.put(region,target);
   if(live.contains(target)&&!occupied.contains(region)){current.put(region,target);runtime.put("region_scenarios",current);changed=true;}
  }
  if(mapped.length()==4&&live.size()==4&&runtime.isNull(EmployeeCatalog.KEY)){
   JSONArray ordered=new JSONArray();for(int index=0;index<mapped.length();index++)ordered.put(mapped.getJSONObject(index).getString("id"));
   String previous=runtime.optString("active_scenario_id");
   String preferred=ids.get(profile.getString("active_scenario_id"));if(!live.contains(preferred))throw new IOException("Preset active scenario unavailable");
   runtime.put(EmployeeCatalog.KEY,new JSONObject().put("source",sourceID).put("ids",ordered).put("regions",presetRegions).put("preferred",preferred).put("previous",previous).put("enabled",true));
   if(!live.contains(previous))runtime.put("active_scenario_id",preferred);
   changed=true;
  }
  return changed?Libbox.applyProfileLibraryRuntime(library,runtime.toString()):library;
 }
}
