import { mount } from 'svelte';
import '../lib/base.css';
import { APP_NAME } from '../lib/brand';
import Public from './Public.svelte';

document.title = APP_NAME;
mount(Public, { target: document.getElementById('app')! });
